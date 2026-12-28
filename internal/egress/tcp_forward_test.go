package egress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

type tcpStubResolver struct {
	addrs map[string][]net.IPAddr
	calls atomic.Int64
}

func (s *tcpStubResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	s.calls.Add(1)
	if ips, ok := s.addrs[host]; ok {
		return ips, nil
	}
	return nil, errors.New("no such host")
}

func startTCPEchoServer(t *testing.T) (string, int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				b, _ := io.ReadAll(conn)
				_, _ = conn.Write(append([]byte("echo:"), b...))
			}(c)
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	return ln.Addr().String(), port, func() { _ = ln.Close() }
}

func sendConnect(t *testing.T, proxyAddr, target, payload string) (int, string, string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", proxyAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial proxy %s: %v", proxyAddr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT response: %v", err)
	}
	reason := resp.Header.Get("X-ACF-Egress-Reason")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, reason, ""
	}
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatalf("write tunnel payload: %v", err)
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	got, err := io.ReadAll(br)
	if err != nil {
		t.Fatalf("read tunnel reply: %v", err)
	}
	return resp.StatusCode, reason, string(got)
}

func TestCompilePolicyWithHostPorts(t *testing.T) {
	pol, err := CompilePolicyWithHostPorts("client-a", []string{"db.example.com:5432"}, []int{6379, 5432, 6379})
	if err != nil {
		t.Fatalf("CompilePolicyWithHostPorts: %v", err)
	}
	if !slices.Equal(pol.HostPorts(), []int{5432, 6379}) {
		t.Fatalf("HostPorts = %v, want [5432 6379]", pol.HostPorts())
	}
	if !pol.AllowsHostPort(5432) || !pol.AllowsHostPort(6379) || pol.AllowsHostPort(3306) {
		t.Fatalf("unexpected AllowsHostPort results")
	}
	for _, badPort := range []int{0, -1, 65536} {
		if _, err := CompilePolicyWithHostPorts("client-a", []string{"db.example.com:5432"}, []int{badPort}); !errors.Is(err, ErrInvalidAllowlist) {
			t.Errorf("bad host_port %d: got %v, want ErrInvalidAllowlist", badPort, err)
		}
	}
	if _, err := CompilePolicyWithHostPorts("client-a", nil, nil); !errors.Is(err, ErrInvalidAllowlist) {
		t.Errorf("empty allowlist and host_ports: got %v, want ErrInvalidAllowlist", err)
	}
	for _, alias := range []string{"host.acf.internal:5432", "host.docker.internal:5432"} {
		if _, err := NormalizeHostPort(alias); err == nil {
			t.Errorf("NormalizeHostPort(%q) succeeded; must be rejected from HTTP allowlist", alias)
		}
	}
}

func TestPlainTCPForwardingAndS19Isolation(t *testing.T) {
	extAddr, extPort, stopExt := startTCPEchoServer(t)
	defer stopExt()
	_, hostPortA, stopHostA := startTCPEchoServer(t)
	defer stopHostA()
	_, hostPortB, stopHostB := startTCPEchoServer(t)
	defer stopHostB()

	extHostPort := net.JoinHostPort("db.external.test", strconv.Itoa(extPort))
	res := &tcpStubResolver{
		addrs: map[string][]net.IPAddr{
			"db.external.test": {{IP: net.ParseIP("93.184.216.34")}},
		},
	}

	proxy := NewProxy(ProxyConfig{
		DefaultBindHost: "127.0.0.1",
		HostTarget:      "127.0.0.1",
		Resolver:        res,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == net.JoinHostPort("93.184.216.34", strconv.Itoa(extPort)) {
				addr = extAddr
			}
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, addr)
		},
	})
	defer func() { _ = proxy.Close(context.Background()) }()

	epA, err := proxy.SetClientWithHostPorts("client-a", []string{extHostPort}, []int{hostPortA}, "")
	if err != nil {
		t.Fatalf("SetClientWithHostPorts(client-a): %v", err)
	}
	if _, err := proxy.SetClientWithHostPorts("client-b", []string{"other.external.test:5432"}, []int{hostPortB}, ""); err != nil {
		t.Fatalf("SetClientWithHostPorts(client-b): %v", err)
	}

	// Allowlisted external_tcp succeeds with proxy-side DNS resolution.
	code, _, body := sendConnect(t, epA.ListenAddr, extHostPort, "ext-ping")
	if code != http.StatusOK || body != "echo:ext-ping" {
		t.Fatalf("external_tcp CONNECT = (%d, %q), want (200, echo:ext-ping)", code, body)
	}

	// Allowlisted host_ports succeeds via both host.acf.internal and host.docker.internal.
	for _, alias := range []string{"host.acf.internal", "host.docker.internal"} {
		tgt := net.JoinHostPort(alias, strconv.Itoa(hostPortA))
		code, _, body = sendConnect(t, epA.ListenAddr, tgt, "host-ping")
		if code != http.StatusOK || body != "echo:host-ping" {
			t.Fatalf("host_port CONNECT %s = (%d, %q), want (200, echo:host-ping)", tgt, code, body)
		}
	}

	// S-19: Unlisted host_port, Client B's host_port, unlisted external_tcp, and raw IP must return 403 with 0 DNS lookups.
	dnsBefore := proxy.DNSLookups()
	denied := []string{
		net.JoinHostPort("host.acf.internal", strconv.Itoa(hostPortB)),
		net.JoinHostPort("host.docker.internal", strconv.Itoa(hostPortB)),
		"host.acf.internal:65432",
		"unlisted.external.test:5432",
		"other.external.test:5432",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(hostPortA)),
	}
	for _, tgt := range denied {
		code, reason, _ := sendConnect(t, epA.ListenAddr, tgt, "")
		if code != http.StatusForbidden {
			t.Fatalf("S-19 expected 403 for %s, got %d (reason=%s)", tgt, code, reason)
		}
	}
	if proxy.DNSLookups() != dnsBefore {
		t.Fatalf("denied CONNECT targets triggered %d DNS lookups, want 0", proxy.DNSLookups()-dnsBefore)
	}

	// HTTP request to host.acf.internal must be refused (host_ports is CONNECT-only).
	httpConn, err := net.DialTimeout("tcp4", epA.ListenAddr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(httpConn, "GET http://host.acf.internal:%d/ HTTP/1.1\r\nHost: host.acf.internal:%d\r\n\r\n", hostPortA, hostPortA)
	httpResp, err := http.ReadResponse(bufio.NewReader(httpConn), nil)
	_ = httpConn.Close()
	if err != nil || httpResp.StatusCode != http.StatusForbidden {
		t.Fatalf("HTTP GET to host_port alias: err=%v resp=%+v, want 403", err, httpResp)
	}

	// Host service down -> 502 Bad Gateway + dial_failed.
	stopHostA()
	code, reason, _ := sendConnect(t, epA.ListenAddr, net.JoinHostPort("host.acf.internal", strconv.Itoa(hostPortA)), "")
	if code != http.StatusBadGateway || reason != ReasonDialFailed {
		t.Fatalf("host service down = (%d, %q), want (502, %q)", code, reason, ReasonDialFailed)
	}

	evs := proxy.BlockedEvents("client-a")
	if len(evs) < len(denied)+1 {
		t.Fatalf("expected >= %d blocked events, got %d", len(denied)+1, len(evs))
	}
}

func TestControlClientSetClientWithHostPorts(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "acf-egress-tcp-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "ctrl.sock")

	proxy := NewProxy(ProxyConfig{DefaultBindHost: "127.0.0.1", HostTarget: "127.0.0.1"})
	defer func() { _ = proxy.Close(context.Background()) }()
	cs, err := NewControlServer(sock, proxy)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	defer func() { _ = cs.Close(context.Background()) }()

	cli := NewControlClient(sock)
	ep, err := cli.SetClientWithHostPorts(context.Background(), "tcp-client", []string{"db.example.com:5432"}, []int{5432, 6379}, "")
	if err != nil {
		t.Fatalf("SetClientWithHostPorts: %v", err)
	}
	if !slices.Equal(ep.HostPorts, []int{5432, 6379}) {
		t.Fatalf("endpoint HostPorts = %v, want [5432 6379]", ep.HostPorts)
	}
	clients, err := cli.Clients(context.Background())
	if err != nil || len(clients) != 1 || !slices.Equal(clients[0].HostPorts, []int{5432, 6379}) {
		t.Fatalf("Clients = (%+v, %v), want HostPorts [5432 6379]", clients, err)
	}
}

func TestHostTargetValidationAndFailClosed(t *testing.T) {
	for _, valid := range []string{"host.docker.internal", "127.0.0.1", "::1", "localhost"} {
		if err := ValidateHostTarget(valid); err != nil {
			t.Errorf("ValidateHostTarget(%q) unexpected error: %v", valid, err)
		}
	}
	for _, bad := range []string{"", "0.0.0.0", "::", "::ffff:0.0.0.0", "fe80::1%eth0", "host.docker.internal:5432", "[::1]", "bad/host", "user@host", "bad host", "host\tname", "127.1"} {
		if err := ValidateHostTarget(bad); err == nil {
			t.Errorf("ValidateHostTarget(%q) = nil, want error", bad)
		}
	}

	var dialed atomic.Int64
	proxy := NewProxy(ProxyConfig{
		DefaultBindHost: "127.0.0.1",
		HostTarget:      "bad/host",
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed.Add(1)
			return nil, errors.New("should not dial")
		},
	})
	defer func() { _ = proxy.Close(context.Background()) }()

	ep, err := proxy.SetClientWithHostPorts("client-a", nil, []int{5432}, "")
	if err != nil {
		t.Fatalf("SetClientWithHostPorts: %v", err)
	}
	code, reason, _ := sendConnect(t, ep.ListenAddr, "host.acf.internal:5432", "")
	if code != http.StatusBadGateway || reason != ReasonDialFailed {
		t.Fatalf("invalid HostTarget CONNECT = (%d, %q), want (502, %q)", code, reason, ReasonDialFailed)
	}
	if dialed.Load() != 0 {
		t.Fatalf("invalid HostTarget dialed %d times, want 0", dialed.Load())
	}
}

func TestHostPortAliasRejectsWhitespaceAndControlChars(t *testing.T) {
	for _, padded := range []string{" host.acf.internal", "host.acf.internal\t", "host.docker.internal "} {
		if IsHostPortAlias(padded) {
			t.Errorf("IsHostPortAlias(%q) = true, want false", padded)
		}
	}

	_, hostPort, stopHost := startTCPEchoServer(t)
	defer stopHost()

	proxy := NewProxy(ProxyConfig{
		DefaultBindHost: "127.0.0.1",
		HostTarget:      "127.0.0.1",
	})
	defer func() { _ = proxy.Close(context.Background()) }()

	ep, err := proxy.SetClientWithHostPorts("client-a", nil, []int{hostPort}, "")
	if err != nil {
		t.Fatalf("SetClientWithHostPorts: %v", err)
	}
	tgt := fmt.Sprintf("host.acf.internal\t:%d", hostPort)
	code, reason, _ := sendConnect(t, ep.ListenAddr, tgt, "")
	if code != http.StatusForbidden || reason != ReasonInvalidTarget {
		t.Fatalf("tab-padded alias CONNECT = (%d, %q), want (403, %q)", code, reason, ReasonInvalidTarget)
	}
}
