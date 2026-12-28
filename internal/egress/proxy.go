package egress

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultConnectTimeout        = 10 * time.Second
	defaultHeaderTimeout         = 15 * time.Second
	defaultResponseHeaderTimeout = 30 * time.Second
	defaultMaxBlockedEvents      = 256
	maxHeaderBytes               = 64 << 10
	maxLoggedTargetLen           = 255
)

var (
	errHeaderTooLarge = errors.New("request headers too large")

	hopByHopHeaders = []string{
		"Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Proxy-Connection",
		"Te",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	}
)

// Resolver performs proxy-side DNS resolution.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// BlockedEvent records a refused egress attempt without auth headers, queries, or bodies.
type BlockedEvent struct {
	Timestamp time.Time `json:"timestamp"`
	ClientID  string    `json:"client_id"`
	Target    string    `json:"target"`
	Reason    string    `json:"reason"`
}

// ClientEndpoint describes an active per-client proxy listener and its compiled allowlist.
type ClientEndpoint struct {
	ClientID   string   `json:"client_id"`
	ListenAddr string   `json:"listen_addr"`
	Allowlist  []string `json:"allowlist"`
	HostPorts  []int    `json:"host_ports,omitempty"`
}

// ProxyConfig configures a shared multi-client egress Proxy.
type ProxyConfig struct {
	// DefaultBindHost is used when SetClient receives an empty listenAddr.
	// Must be a literal non-wildcard IP; if empty, SetClient requires an explicit listenAddr.
	DefaultBindHost string
	// HostTarget overrides the host address dialed for allowlisted host_ports (default "host.docker.internal").
	HostTarget string
	// AllowIPv6 permits dialing public IPv6 addresses (default false; private/ULA always blocked).
	AllowIPv6 bool
	// Resolver overrides proxy-side DNS resolution (default net.DefaultResolver).
	Resolver Resolver
	// DialContext overrides outbound TCP dialing after IP validation (default net.Dialer).
	DialContext func(ctx context.Context, network, address string) (net.Conn, error)
	// ConnectTimeout bounds DNS resolution + upstream TCP dial (default 10s).
	ConnectTimeout time.Duration
	// ReadHeaderTimeout bounds client HTTP request header reads (default 15s).
	ReadHeaderTimeout time.Duration
	// ResponseHeaderTimeout bounds upstream HTTP response headers (default 30s).
	ResponseHeaderTimeout time.Duration
	// MaxBlockedEvents sets the bounded ring buffer capacity (default 256).
	MaxBlockedEvents int
	// OnBlocked is called outside internal locks on every refused request.
	OnBlocked func(BlockedEvent)
	// Now overrides clock for deterministic tests.
	Now func() time.Time
}

type clientListener struct {
	id         string
	reqAddr    string
	listenAddr string
	ln         net.Listener
	policy     atomic.Pointer[Policy]
	baseCtx    context.Context
	cancel     context.CancelFunc

	connMu      sync.Mutex
	closing     bool
	activeConns map[net.Conn]struct{}
	wg          sync.WaitGroup
}

func (cl *clientListener) trackConn(c net.Conn) bool {
	cl.connMu.Lock()
	if cl.closing {
		cl.connMu.Unlock()
		_ = c.Close()
		return false
	}
	cl.activeConns[c] = struct{}{}
	cl.connMu.Unlock()
	return true
}

func (cl *clientListener) untrackConn(c net.Conn) {
	cl.connMu.Lock()
	delete(cl.activeConns, c)
	cl.connMu.Unlock()
}

func (cl *clientListener) shutdown(ctx context.Context) error {
	cl.cancel()
	err := cl.ln.Close()
	cl.connMu.Lock()
	cl.closing = true
	for c := range cl.activeConns {
		_ = c.Close()
	}
	cl.connMu.Unlock()

	done := make(chan struct{})
	go func() {
		cl.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Proxy is the shared multi-client egress proxy with one dedicated listener per client.
type Proxy struct {
	cfg        ProxyConfig
	hostTarget string
	resolver   Resolver
	dialFn     func(ctx context.Context, network, address string) (net.Conn, error)
	nowFn      func() time.Time
	dnsLookups atomic.Int64

	mu      sync.Mutex
	closed  bool
	clients map[string]*clientListener

	evMu   sync.Mutex
	events []BlockedEvent
	evHead int
	evFull bool
}

// NewProxy creates a shared egress proxy ready to host per-client listeners.
func NewProxy(cfg ProxyConfig) *Proxy {
	cfg.DefaultBindHost = strings.TrimSpace(cfg.DefaultBindHost)
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = defaultConnectTimeout
	}
	if cfg.ReadHeaderTimeout <= 0 {
		cfg.ReadHeaderTimeout = defaultHeaderTimeout
	}
	if cfg.ResponseHeaderTimeout <= 0 {
		cfg.ResponseHeaderTimeout = defaultResponseHeaderTimeout
	}
	if cfg.MaxBlockedEvents <= 0 {
		cfg.MaxBlockedEvents = defaultMaxBlockedEvents
	}
	resolver := cfg.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	dialFn := cfg.DialContext
	if dialFn == nil {
		d := &net.Dialer{Timeout: cfg.ConnectTimeout, KeepAlive: 30 * time.Second}
		dialFn = d.DialContext
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	hostTarget := cfg.HostTarget
	if hostTarget == "" {
		hostTarget = "host.docker.internal"
	} else if err := ValidateHostTarget(hostTarget); err != nil {
		hostTarget = ""
	}
	return &Proxy{
		cfg:        cfg,
		hostTarget: hostTarget,
		resolver:   resolver,
		dialFn:     dialFn,
		nowFn:      nowFn,
		clients:    make(map[string]*clientListener),
		events:     make([]BlockedEvent, cfg.MaxBlockedEvents),
	}
}

// SetClient compiles and activates a client's allowlist on a dedicated listener.
// If allowlist validation fails, any existing client listener and policy remain untouched.
func (p *Proxy) SetClient(clientID string, allowlist []string, listenAddr string) (ClientEndpoint, error) {
	return p.SetClientWithHostPorts(clientID, allowlist, nil, listenAddr)
}

// SetClientWithHostPorts compiles and activates a client's allowlist and host_ports on a dedicated listener.
// If validation fails, any existing client listener and policy remain untouched.
func (p *Proxy) SetClientWithHostPorts(clientID string, allowlist []string, hostPorts []int, listenAddr string) (ClientEndpoint, error) {
	pol, err := CompilePolicyWithHostPorts(clientID, allowlist, hostPorts)
	if err != nil {
		return ClientEndpoint{}, err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ClientEndpoint{}, errors.New("egress proxy is closed")
	}
	existing := p.clients[clientID]
	if existing != nil && (listenAddr == "" || listenAddr == existing.reqAddr || listenAddr == existing.listenAddr) {
		existing.policy.Store(pol)
		ep := ClientEndpoint{ClientID: clientID, ListenAddr: existing.listenAddr, Allowlist: pol.Entries(), HostPorts: pol.HostPorts()}
		p.mu.Unlock()
		return ep, nil
	}

	bindAddr := listenAddr
	if bindAddr == "" {
		if p.cfg.DefaultBindHost == "" {
			p.mu.Unlock()
			return ClientEndpoint{}, fmt.Errorf("%w: listen_addr required when no default bind host is configured", ErrInvalidBindAddr)
		}
		bindAddr = net.JoinHostPort(p.cfg.DefaultBindHost, "0")
	}
	cl, err := p.startClientListener(clientID, bindAddr, pol)
	if err != nil {
		p.mu.Unlock()
		return ClientEndpoint{}, err
	}
	p.clients[clientID] = cl
	ep := ClientEndpoint{ClientID: clientID, ListenAddr: cl.listenAddr, Allowlist: pol.Entries(), HostPorts: pol.HostPorts()}
	p.mu.Unlock()

	if existing != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = existing.shutdown(ctx)
		cancel()
	}
	return ep, nil
}

// ValidateBindHost rejects empty, non-IP, zoned, or wildcard/unspecified bind hosts (0.0.0.0, ::).
func ValidateBindHost(host string) error {
	if host == "" || hasUnsafeChars(host) {
		return fmt.Errorf("%w: non-wildcard bind host required", ErrInvalidBindAddr)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: bind host must be a literal non-wildcard IP (%q)", ErrInvalidBindAddr, host)
	}
	if addr.Zone() != "" || addr.IsUnspecified() || addr.Unmap().IsUnspecified() {
		return fmt.Errorf("%w: wildcard/unspecified or zoned bind host %q is forbidden", ErrInvalidBindAddr, host)
	}
	return nil
}

func validateBindAddr(bindAddr string) error {
	if bindAddr == "" || hasUnsafeChars(bindAddr) {
		return fmt.Errorf("%w: empty or unsafe bind address", ErrInvalidBindAddr)
	}
	host, portStr, err := net.SplitHostPort(bindAddr)
	if err != nil || host == "" {
		return fmt.Errorf("%w: explicit non-wildcard host:port required (%q)", ErrInvalidBindAddr, bindAddr)
	}
	if _, err := parseStrictPortMin(portStr, 0); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidBindAddr, err)
	}
	return ValidateBindHost(host)
}

func (p *Proxy) startClientListener(clientID, bindAddr string, pol *Policy) (*clientListener, error) {
	if err := validateBindAddr(bindAddr); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp4", bindAddr)
	if err != nil {
		return nil, fmt.Errorf("listen %s for client %s: %w", bindAddr, clientID, err)
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	cl := &clientListener{
		id:          clientID,
		reqAddr:     bindAddr,
		listenAddr:  ln.Addr().String(),
		ln:          ln,
		baseCtx:     baseCtx,
		cancel:      cancel,
		activeConns: make(map[net.Conn]struct{}),
	}
	cl.policy.Store(pol)
	cl.wg.Add(1)
	go func() {
		defer cl.wg.Done()
		p.acceptLoop(cl)
	}()
	return cl, nil
}

func (p *Proxy) acceptLoop(cl *clientListener) {
	for {
		conn, err := cl.ln.Accept()
		if err != nil {
			return
		}
		if !cl.trackConn(conn) {
			return
		}
		cl.wg.Add(1)
		go func() {
			defer cl.wg.Done()
			defer cl.untrackConn(conn)
			defer conn.Close()
			p.serveConn(cl, conn)
		}()
	}
}

// RemoveClient stops and removes a client's dedicated listener.
func (p *Proxy) RemoveClient(clientID string) error {
	if err := ValidateClientID(clientID); err != nil {
		return err
	}
	p.mu.Lock()
	cl, ok := p.clients[clientID]
	if ok {
		delete(p.clients, clientID)
	}
	p.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrClientNotFound, clientID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return cl.shutdown(ctx)
}

// Clients returns a sorted snapshot of active client listeners.
func (p *Proxy) Clients() []ClientEndpoint {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]ClientEndpoint, 0, len(p.clients))
	for _, cl := range p.clients {
		pol := cl.policy.Load()
		out = append(out, ClientEndpoint{
			ClientID:   cl.id,
			ListenAddr: cl.listenAddr,
			Allowlist:  pol.Entries(),
			HostPorts:  pol.HostPorts(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClientID < out[j].ClientID })
	return out
}

// DNSLookups returns the total count of proxy-side DNS lookups performed.
func (p *Proxy) DNSLookups() int64 { return p.dnsLookups.Load() }

// BlockedEvents returns recorded blocked attempts in chronological order.
// If clientID is non-empty, only events for that client are returned.
func (p *Proxy) BlockedEvents(clientID string) []BlockedEvent {
	p.evMu.Lock()
	defer p.evMu.Unlock()
	capN := len(p.events)
	var ordered []BlockedEvent
	if p.evFull {
		ordered = make([]BlockedEvent, 0, capN)
		ordered = append(ordered, p.events[p.evHead:]...)
		ordered = append(ordered, p.events[:p.evHead]...)
	} else {
		ordered = append([]BlockedEvent(nil), p.events[:p.evHead]...)
	}
	if clientID == "" {
		return ordered
	}
	filtered := make([]BlockedEvent, 0, len(ordered))
	for _, ev := range ordered {
		if ev.ClientID == clientID {
			filtered = append(filtered, ev)
		}
	}
	return filtered
}

// Close gracefully stops all client listeners and active tunnels.
func (p *Proxy) Close(ctx context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	list := make([]*clientListener, 0, len(p.clients))
	for _, cl := range p.clients {
		list = append(list, cl)
	}
	p.clients = make(map[string]*clientListener)
	p.mu.Unlock()

	var errs []error
	for _, cl := range list {
		if err := cl.shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Proxy) recordBlocked(clientID, rawTarget, reason string) {
	ev := BlockedEvent{
		Timestamp: p.nowFn(),
		ClientID:  clientID,
		Target:    sanitizeTargetForLog(rawTarget),
		Reason:    reason,
	}
	p.evMu.Lock()
	p.events[p.evHead] = ev
	p.evHead = (p.evHead + 1) % len(p.events)
	if p.evHead == 0 {
		p.evFull = true
	}
	p.evMu.Unlock()
	if p.cfg.OnBlocked != nil {
		p.cfg.OnBlocked(ev)
	}
}

func (p *Proxy) writeError(conn net.Conn, status int, reason string) {
	body := fmt.Sprintf("egress denied: %s\n", reason)
	if status != http.StatusForbidden {
		body = fmt.Sprintf("egress upstream error: %s\n", reason)
	}
	_, _ = fmt.Fprintf(conn,
		"HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nX-ACF-Egress-Reason: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), reason, len(body), body,
	)
}

func (p *Proxy) denyConn(conn net.Conn, clientID, rawTarget, reason string) {
	p.recordBlocked(clientID, rawTarget, reason)
	p.writeError(conn, http.StatusForbidden, reason)
}

func (p *Proxy) serveConn(cl *clientListener, conn net.Conn) {
	if err := conn.SetReadDeadline(time.Now().Add(p.cfg.ReadHeaderTimeout)); err != nil {
		return
	}
	br := bufio.NewReaderSize(conn, 8<<10)
	rawHead, err := readRawHeaderBlock(br, maxHeaderBytes)
	if err != nil {
		if errors.Is(err, errHeaderTooLarge) {
			p.writeError(conn, http.StatusRequestHeaderFieldsTooLarge, ReasonInvalidTarget)
		}
		return
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return
	}

	reqLine, wireHosts, badHost := inspectRawHeaders(rawHead)
	if badHost || len(wireHosts) > 1 {
		target := ""
		if len(wireHosts) > 0 {
			target = wireHosts[0]
		}
		p.denyConn(conn, cl.id, target, ReasonHostMismatch)
		return
	}
	combined := bufio.NewReader(io.MultiReader(bytes.NewReader(rawHead), br))
	r, err := http.ReadRequest(combined)
	if err != nil {
		// Fail closed as 403 when a CONNECT or proxy request line contains userinfo or invalid authority.
		parts := strings.SplitN(reqLine, " ", 3)
		if len(parts) >= 2 && strings.Contains(stripSchemeAndPath(parts[1]), "@") {
			p.denyConn(conn, cl.id, parts[1], ReasonUserinfo)
			return
		}
		if len(parts) >= 2 && parts[0] == http.MethodConnect {
			p.denyConn(conn, cl.id, parts[1], ReasonInvalidTarget)
			return
		}
		p.writeError(conn, http.StatusBadRequest, ReasonInvalidTarget)
		return
	}
	defer r.Body.Close()

	pol := cl.policy.Load()
	if r.Method == http.MethodConnect {
		p.handleConnect(cl, pol, conn, combined, r, wireHosts)
		return
	}
	p.handleHTTP(cl, pol, conn, r, wireHosts)
}

func (p *Proxy) handleConnect(cl *clientListener, pol *Policy, clientConn net.Conn, clientReader io.Reader, r *http.Request, wireHosts []string) {
	rawTarget := r.RequestURI
	if rawTarget == "" {
		rawTarget = r.Host
	}
	if r.URL.User != nil || strings.Contains(rawTarget, "@") || strings.Contains(r.Host, "@") {
		p.denyConn(clientConn, cl.id, rawTarget, ReasonUserinfo)
		return
	}
	if len(wireHosts) != 1 || wireHosts[0] == "" || !strings.EqualFold(wireHosts[0], rawTarget) || !strings.EqualFold(r.Host, wireHosts[0]) {
		p.denyConn(clientConn, cl.id, rawTarget, ReasonHostMismatch)
		return
	}
	if rawTarget == "" || hasUnsafeChars(rawTarget) {
		p.denyConn(clientConn, cl.id, rawTarget, ReasonInvalidTarget)
		return
	}
	var upstream net.Conn
	var reason string
	var status int
	var logTarget string

	if host, portStr, splitErr := net.SplitHostPort(rawTarget); splitErr == nil && IsHostPortAlias(host) {
		port, portErr := parseStrictPort(portStr)
		if portErr != nil {
			p.denyConn(clientConn, cl.id, rawTarget, ReasonInvalidTarget)
			return
		}
		if !pol.AllowsHostPort(port) {
			p.denyConn(clientConn, cl.id, rawTarget, ReasonNotAllowlisted)
			return
		}
		logTarget = rawTarget
		upstream, reason, status = p.dialHostPort(cl.baseCtx, portStr)
	} else {
		target, vReason, ok := validateAllowedTarget(pol, rawTarget, "")
		if !ok {
			p.denyConn(clientConn, cl.id, rawTarget, vReason)
			return
		}
		logTarget = target
		upstream, reason, status = p.resolveAndDial(cl.baseCtx, target)
	}
	if upstream == nil {
		if status == http.StatusForbidden {
			p.denyConn(clientConn, cl.id, logTarget, reason)
		} else {
			p.recordBlocked(cl.id, logTarget, reason)
			p.writeError(clientConn, status, reason)
		}
		return
	}
	if !cl.trackConn(upstream) {
		return
	}
	defer func() {
		cl.untrackConn(upstream)
		_ = upstream.Close()
	}()

	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, clientReader)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, upstream)
		closeWrite(clientConn)
	}()
	wg.Wait()
}

func (p *Proxy) handleHTTP(cl *clientListener, pol *Policy, clientConn net.Conn, r *http.Request, wireHosts []string) {
	if !r.URL.IsAbs() {
		target := ""
		if len(wireHosts) > 0 {
			target = wireHosts[0]
		}
		p.denyConn(clientConn, cl.id, target, ReasonRelativeURI)
		return
	}
	if !strings.EqualFold(r.URL.Scheme, "http") {
		p.denyConn(clientConn, cl.id, r.URL.Host, ReasonUnsupportedProto)
		return
	}
	if r.URL.User != nil {
		p.denyConn(clientConn, cl.id, r.URL.Host, ReasonUserinfo)
		return
	}
	if len(wireHosts) != 1 || wireHosts[0] == "" {
		p.denyConn(clientConn, cl.id, r.URL.Host, ReasonHostMismatch)
		return
	}
	if strings.Contains(wireHosts[0], "@") {
		p.denyConn(clientConn, cl.id, r.URL.Host, ReasonUserinfo)
		return
	}

	urlTarget, reason, ok := validateAllowedTarget(pol, r.URL.Host, "80")
	if !ok {
		p.denyConn(clientConn, cl.id, r.URL.Host, reason)
		return
	}
	hostTarget, _, hostOK := normalizeAuthorityWithDefaultPort(wireHosts[0], "80")
	if !hostOK || hostTarget != urlTarget {
		p.denyConn(clientConn, cl.id, r.URL.Host, ReasonHostMismatch)
		return
	}

	resolvedAddr, reason, status := p.resolveTargetIP(cl.baseCtx, urlTarget)
	if resolvedAddr == "" {
		if status == http.StatusForbidden {
			p.denyConn(clientConn, cl.id, urlTarget, reason)
		} else {
			p.recordBlocked(cl.id, urlTarget, reason)
			p.writeError(clientConn, status, reason)
		}
		return
	}

	outReq := r.Clone(cl.baseCtx)
	outReq.RequestURI = ""
	outReq.URL.Scheme = "http"
	outReq.Host = wireHosts[0]
	stripHopByHopHeaders(outReq.Header)

	tr := &http.Transport{
		Proxy:                 nil,
		DisableKeepAlives:     true,
		DisableCompression:    true,
		ResponseHeaderTimeout: p.cfg.ResponseHeaderTimeout,
		DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
			return p.dialFn(dctx, "tcp", resolvedAddr)
		},
	}
	defer tr.CloseIdleConnections()

	resp, err := tr.RoundTrip(outReq)
	if err != nil {
		p.recordBlocked(cl.id, urlTarget, ReasonDialFailed)
		p.writeError(clientConn, http.StatusBadGateway, ReasonDialFailed)
		return
	}
	defer resp.Body.Close()

	stripHopByHopHeaders(resp.Header)
	resp.Close = true
	resp.Header.Set("Connection", "close")
	_ = resp.Write(clientConn)
}

func (p *Proxy) resolveTargetIP(ctx context.Context, normalizedTarget string) (string, string, int) {
	host, port, err := net.SplitHostPort(normalizedTarget)
	if err != nil {
		return "", ReasonInvalidTarget, http.StatusForbidden
	}
	lookupCtx, cancel := context.WithTimeout(ctx, p.cfg.ConnectTimeout)
	defer cancel()

	p.dnsLookups.Add(1)
	ips, err := p.resolver.LookupIPAddr(lookupCtx, host)
	if err != nil || len(ips) == 0 {
		return "", ReasonDNSFailed, http.StatusBadGateway
	}

	var chosen netip.Addr
	sawIPv6Blocked := false
	for _, ipAddr := range ips {
		if ipAddr.Zone != "" {
			return "", ReasonPrivateIPBlocked, http.StatusForbidden
		}
		addr, ok := netip.AddrFromSlice(ipAddr.IP)
		if !ok {
			return "", ReasonPrivateIPBlocked, http.StatusForbidden
		}
		reason, allowed := CheckResolvedIP(addr, p.cfg.AllowIPv6)
		if !allowed {
			if reason == ReasonIPv6Blocked {
				sawIPv6Blocked = true
				continue
			}
			// Fail closed if any resolved record points to a private/loopback/link-local/reserved IP.
			return "", reason, http.StatusForbidden
		}
		if !chosen.IsValid() {
			chosen = addr.Unmap()
		}
	}
	if !chosen.IsValid() {
		if sawIPv6Blocked {
			return "", ReasonIPv6Blocked, http.StatusForbidden
		}
		return "", ReasonDNSFailed, http.StatusBadGateway
	}
	return net.JoinHostPort(chosen.String(), port), "", http.StatusOK
}

func (p *Proxy) resolveAndDial(ctx context.Context, normalizedTarget string) (net.Conn, string, int) {
	resolvedAddr, reason, status := p.resolveTargetIP(ctx, normalizedTarget)
	if resolvedAddr == "" {
		return nil, reason, status
	}
	dialCtx, cancel := context.WithTimeout(ctx, p.cfg.ConnectTimeout)
	defer cancel()
	conn, err := p.dialFn(dialCtx, "tcp", resolvedAddr)
	if err != nil {
		return nil, ReasonDialFailed, http.StatusBadGateway
	}
	return conn, "", http.StatusOK
}

func (p *Proxy) dialHostPort(ctx context.Context, portStr string) (net.Conn, string, int) {
	if p.hostTarget == "" {
		return nil, ReasonDialFailed, http.StatusBadGateway
	}
	dialCtx, cancel := context.WithTimeout(ctx, p.cfg.ConnectTimeout)
	defer cancel()
	conn, err := p.dialFn(dialCtx, "tcp", net.JoinHostPort(p.hostTarget, portStr))
	if err != nil {
		return nil, ReasonDialFailed, http.StatusBadGateway
	}
	return conn, "", http.StatusOK
}

func readRawHeaderBlock(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf bytes.Buffer
	atLineStart := true
	for {
		line, err := br.ReadSlice('\n')
		if len(line) > 0 {
			if buf.Len()+len(line) > maxBytes {
				return nil, errHeaderTooLarge
			}
			buf.Write(line)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			atLineStart = false
			continue
		}
		if err != nil {
			return nil, err
		}
		if atLineStart && (bytes.Equal(line, []byte("\r\n")) || bytes.Equal(line, []byte("\n"))) {
			return buf.Bytes(), nil
		}
		atLineStart = true
	}
}

func inspectRawHeaders(raw []byte) (reqLine string, wireHosts []string, badHost bool) {
	lines := strings.Split(string(raw), "\n")
	if len(lines) == 0 {
		return "", nil, false
	}
	reqLine = strings.TrimRight(lines[0], "\r")
	prevWasHost := false
	for _, line := range lines[1:] {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			break
		}
		if line[0] == ' ' || line[0] == '\t' {
			if prevWasHost {
				badHost = true
			}
			continue
		}
		prevWasHost = false
		if colon := strings.IndexByte(line, ':'); colon > 0 {
			name := line[:colon]
			if strings.EqualFold(strings.TrimSpace(name), "Host") {
				prevWasHost = true
				if name != strings.TrimSpace(name) {
					badHost = true
				}
				wireHosts = append(wireHosts, strings.TrimSpace(line[colon+1:]))
			}
		}
	}
	return reqLine, wireHosts, badHost
}

func validateAllowedTarget(pol *Policy, rawAuthority, defaultPort string) (string, string, bool) {
	norm, reason, ok := normalizeAuthorityWithDefaultPort(rawAuthority, defaultPort)
	if !ok {
		return "", reason, false
	}
	if !pol.Allows(norm) {
		return "", ReasonNotAllowlisted, false
	}
	return norm, "", true
}

func normalizeAuthorityWithDefaultPort(rawAuthority, defaultPort string) (string, string, bool) {
	cand := rawAuthority
	if defaultPort != "" && !strings.HasPrefix(cand, "[") && !strings.Contains(cand, ":") {
		cand = net.JoinHostPort(cand, defaultPort)
	}
	norm, err := NormalizeHostPort(cand)
	if err != nil {
		switch {
		case errors.Is(err, ErrRawIPForbidden):
			return "", ReasonRawIPForbidden, false
		case errors.Is(err, ErrGitHubForbidden):
			return "", ReasonGitHubForbidden, false
		default:
			return "", ReasonInvalidTarget, false
		}
	}
	return norm, "", true
}

func stripHopByHopHeaders(h http.Header) {
	for _, connVal := range h.Values("Connection") {
		for _, tok := range strings.Split(connVal, ",") {
			if name := strings.TrimSpace(tok); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range hopByHopHeaders {
		h.Del(name)
	}
}

func stripSchemeAndPath(raw string) string {
	s := raw
	if idx := strings.Index(s, "://"); idx >= 0 && strings.IndexAny(s[:idx], "/?# \t\r\n") < 0 {
		s = s[idx+3:]
	}
	if idx := strings.IndexAny(s, "/?# \t\r\n"); idx >= 0 {
		s = s[:idx]
	}
	return s
}

func sanitizeTargetForLog(raw string) string {
	s := stripSchemeAndPath(raw)
	if idx := strings.LastIndex(s, "@"); idx >= 0 {
		s = s[idx+1:]
	}
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < maxLoggedTargetLen; i++ {
		if s[i] > 0x20 && s[i] < 0x7f {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}
