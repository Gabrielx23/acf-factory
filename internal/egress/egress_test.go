package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubResolver struct {
	mu      sync.Mutex
	records map[string][]net.IPAddr
	calls   []string
}

func (r *stubResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, host)
	ips, ok := r.records[host]
	if !ok {
		return nil, errors.New("nxdomain")
	}
	return ips, nil
}

func (r *stubResolver) CallCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func TestCompilePolicyFailClosed(t *testing.T) {
	if _, err := CompilePolicy("UPPER", []string{"example.com:443"}); !errors.Is(err, ErrInvalidClientID) {
		t.Fatalf("expected ErrInvalidClientID, got %v", err)
	}
	if _, err := CompilePolicy("../bad", []string{"example.com:443"}); !errors.Is(err, ErrInvalidClientID) {
		t.Fatalf("expected ErrInvalidClientID, got %v", err)
	}
	if _, err := CompilePolicy("client-a", nil); !errors.Is(err, ErrInvalidAllowlist) {
		t.Fatalf("expected empty allowlist error, got %v", err)
	}

	badEntries := []string{
		"",
		" example.com:443",
		"example.com:443 ",
		"example.com:443\r\n",
		"example.com",
		"example.com:0",
		"example.com:65536",
		"example.com:0443",
		"example.com:-1",
		"*.example.com:443",
		"localhost:443",
		"sub.localhost:443",
		"intranet:443",
		"example.com.:443",
		"1.2.3.4:443",
		"127.1:443",
		"0177.0.0.1:443",
		"0x7f.0.0.1:443",
		"2130706433:443",
		"[::1]:443",
		"[2606:2800:220:1:248:1893:25c8:1946]:443",
		"github.com:443",
		"api.github.com:443",
		"uploads.github.com:443",
		"GITHUB.COM:443",
	}
	for _, bad := range badEntries {
		if _, err := CompilePolicy("client-a", []string{bad}); err == nil {
			t.Errorf("expected allowlist entry %q to fail closed", bad)
		}
	}

	pol, err := CompilePolicy("client-a", []string{"API.Anthropic.com:443", "api.anthropic.com:443", "claude.ai:443"})
	if err != nil {
		t.Fatalf("CompilePolicy valid: %v", err)
	}
	if got := strings.Join(pol.Entries(), ","); got != "api.anthropic.com:443,claude.ai:443" {
		t.Fatalf("unexpected compiled entries: %s", got)
	}
	if !pol.Allows("api.anthropic.com:443") || pol.Allows("api.anthropic.com:80") {
		t.Fatalf("unexpected Allows behavior")
	}

	// Verify SPIKE-01 harness defaults compile cleanly and exclude updaters/telemetry.
	for _, h := range []string{"claude", "agy"} {
		defs, err := DefaultAllowlist(h)
		if err != nil {
			t.Fatalf("DefaultAllowlist(%s): %v", h, err)
		}
		dp, err := CompilePolicy("client-"+h, defs)
		if err != nil {
			t.Fatalf("CompilePolicy default %s: %v", h, err)
		}
		for _, blocked := range []string{
			"downloads.claude.ai:443",
			"storage.googleapis.com:443",
			"http-intake.logs.us5.datadoghq.com:443",
			"antigravity-cli-auto-updater-974169037036.us-central1.run.app:443",
		} {
			if dp.Allows(blocked) {
				t.Fatalf("default %s allowlist must not include %s", h, blocked)
			}
		}
	}
	if _, err := DefaultAllowlist("unknown"); err == nil {
		t.Fatalf("expected error for unknown harness")
	}
}

func TestProxyIsolationAndEnforcement(t *testing.T) {
	var seenProxyAuth, seenProxyConn, seenAuth atomic.Value
	httpUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenProxyAuth.Store(r.Header.Get("Proxy-Authorization"))
		seenProxyConn.Store(r.Header.Get("Proxy-Connection"))
		seenAuth.Store(r.Header.Get("Authorization"))
		_, _ = fmt.Fprintf(w, "http-ok:%s", r.Host)
	}))
	defer httpUp.Close()

	tlsUp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "tls-ok:%s", r.Host)
	}))
	defer tlsUp.Close()

	httpUpAddr := strings.TrimPrefix(httpUp.URL, "http://")
	tlsUpAddr := strings.TrimPrefix(tlsUp.URL, "https://")

	res := &stubResolver{records: map[string][]net.IPAddr{
		"allowed-a.test": {{IP: net.ParseIP("93.184.216.34")}},
		"allowed-b.test": {{IP: net.ParseIP("93.184.216.35")}},
		"evil.example":   {{IP: net.ParseIP("93.184.216.36")}},
	}}
	dialRoutes := map[string]string{
		"93.184.216.34:80":  httpUpAddr,
		"93.184.216.34:443": tlsUpAddr,
		"93.184.216.35:80":  httpUpAddr,
		"93.184.216.35:443": tlsUpAddr,
	}

	var cbMu sync.Mutex
	var cbEvents []BlockedEvent
	proxy := NewProxy(ProxyConfig{
		DefaultBindHost:  "127.0.0.1",
		Resolver:         res,
		MaxBlockedEvents: 32,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			target, ok := dialRoutes[addr]
			if !ok {
				return nil, fmt.Errorf("unexpected dial to %s", addr)
			}
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, target)
		},
		OnBlocked: func(ev BlockedEvent) {
			cbMu.Lock()
			cbEvents = append(cbEvents, ev)
			cbMu.Unlock()
		},
	})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := proxy.Close(ctx); err != nil {
			t.Errorf("proxy.Close: %v", err)
		}
	}()

	epA, err := proxy.SetClient("client-a", []string{"allowed-a.test:443", "allowed-a.test:80"}, "")
	if err != nil {
		t.Fatalf("SetClient(a): %v", err)
	}
	epB, err := proxy.SetClient("client-b", []string{"allowed-b.test:443", "allowed-b.test:80"}, "")
	if err != nil {
		t.Fatalf("SetClient(b): %v", err)
	}
	if epA.ListenAddr == epB.ListenAddr {
		t.Fatalf("clients must have dedicated listeners: %s", epA.ListenAddr)
	}

	// Failed reload must keep prior valid policy intact.
	if _, err := proxy.SetClient("client-a", []string{"github.com:443"}, ""); err == nil {
		t.Fatalf("expected bad reload to fail")
	}

	// 1. Allowed HTTPS CONNECT via Client A.
	proxyURLA, err := FormatProxyURL(epA.ListenAddr)
	if err != nil {
		t.Fatalf("FormatProxyURL: %v", err)
	}
	puA, _ := url.Parse(proxyURLA)
	tlsClientA := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(puA),
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
		Timeout: 5 * time.Second,
	}
	resp, err := tlsClientA.Get("https://allowed-a.test:443/ping")
	if err != nil {
		t.Fatalf("allowed CONNECT failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(body), "tls-ok:") {
		t.Fatalf("unexpected CONNECT response: status=%d body=%q", resp.StatusCode, string(body))
	}

	// 2. Allowed absolute-URI HTTP via Client A + hop-by-hop header stripping.
	req, _ := http.NewRequest(http.MethodGet, "http://allowed-a.test:80/hello", nil)
	req.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	req.Header.Set("Proxy-Connection", "keep-alive")
	req.Header.Set("Authorization", "Bearer app-token")
	resp, err = tlsClientA.Do(req)
	if err != nil {
		t.Fatalf("allowed HTTP failed: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(body), "http-ok:") {
		t.Fatalf("unexpected HTTP response: status=%d body=%q", resp.StatusCode, string(body))
	}
	if seenProxyAuth.Load() != "" || seenProxyConn.Load() != "" {
		t.Fatalf("hop-by-hop headers leaked upstream: Proxy-Authorization=%q Proxy-Connection=%q", seenProxyAuth.Load(), seenProxyConn.Load())
	}
	if seenAuth.Load() != "Bearer app-token" {
		t.Fatalf("expected end-to-end Authorization preserved, got %q", seenAuth.Load())
	}

	// 2b. Allowed absolute-URI HTTP with omitted default :80 port.
	if status := sendRawProxyReq(t, epA.ListenAddr, "GET http://allowed-a.test/omitted-port HTTP/1.1\r\nHost: allowed-a.test\r\n\r\n"); status != http.StatusOK {
		t.Fatalf("expected 200 for HTTP with omitted :80, got %d", status)
	}

	// 3. Allowed CONNECT via Client B.
	proxyURLB, _ := FormatProxyURL(epB.ListenAddr)
	puB, _ := url.Parse(proxyURLB)
	tlsClientB := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(puB),
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
		Timeout: 5 * time.Second,
	}
	resp, err = tlsClientB.Get("https://allowed-b.test:443/ping")
	if err != nil {
		t.Fatalf("allowed CONNECT via B failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for B, got %d", resp.StatusCode)
	}

	// 4. Denied requests on Client A must all return 403 and trigger ZERO DNS lookups.
	dnsBefore := res.CallCount()
	rawDenied := []struct {
		name string
		raw  string
	}{
		{"sibling-client-connect", "CONNECT allowed-b.test:443 HTTP/1.1\r\nHost: allowed-b.test:443\r\n\r\n"},
		{"unlisted-host-connect", "CONNECT evil.example:443 HTTP/1.1\r\nHost: evil.example:443\r\n\r\n"},
		{"wrong-port-connect", "CONNECT allowed-a.test:8080 HTTP/1.1\r\nHost: allowed-a.test:8080\r\n\r\n"},
		{"raw-ipv4-connect", "CONNECT 1.1.1.1:443 HTTP/1.1\r\nHost: 1.1.1.1:443\r\n\r\n"},
		{"raw-ipv6-connect", "CONNECT [2606:2800:220:1:248:1893:25c8:1946]:443 HTTP/1.1\r\nHost: [2606:2800:220:1:248:1893:25c8:1946]:443\r\n\r\n"},
		{"github-connect", "CONNECT github.com:443 HTTP/1.1\r\nHost: github.com:443\r\n\r\n"},
		{"connect-host-mismatch", "CONNECT evil.example:443 HTTP/1.1\r\nHost: allowed-a.test:443\r\n\r\n"},
		{"connect-userinfo", "CONNECT user:SECRET_PASS@allowed-a.test:443 HTTP/1.1\r\nHost: user:SECRET_PASS@allowed-a.test:443\r\n\r\n"},
		{"http-relative-uri", "GET /relative?token=SECRET_QUERY HTTP/1.1\r\nHost: allowed-a.test:80\r\nAuthorization: Bearer SECRET_AUTH\r\n\r\n"},
		{"http-host-mismatch", "GET http://allowed-a.test:80/x?token=SECRET_QUERY HTTP/1.1\r\nHost: evil.example:80\r\nProxy-Authorization: Basic SECRET_PROXY\r\n\r\n"},
		{"http-duplicate-host", "GET http://allowed-a.test:80/x HTTP/1.1\r\nHost: allowed-a.test:80\r\nHost: evil.example:80\r\n\r\n"},
		{"http-userinfo", "GET http://user:SECRET_PASS@allowed-a.test:80/x HTTP/1.1\r\nHost: allowed-a.test:80\r\n\r\n"},
		{"http-sibling-host", "GET http://allowed-b.test:80/x?token=SECRET_QUERY HTTP/1.1\r\nHost: allowed-b.test:80\r\nAuthorization: Bearer SECRET_AUTH\r\nContent-Length: 11\r\n\r\nSECRET_BODY"},
		{"http-bad-scheme-https", "GET https://allowed-a.test:443/x HTTP/1.1\r\nHost: allowed-a.test:443\r\n\r\n"},
		{"http-bad-scheme-ftp", "GET ftp://allowed-a.test:21/x HTTP/1.1\r\nHost: allowed-a.test:21\r\n\r\n"},
		{"connect-obs-fold-host", "CONNECT allowed-a.test:443 HTTP/1.1\r\nHost: allowed-a.test:443\r\n evil.example\r\n\r\n"},
		{"connect-obs-fold-empty-host", "CONNECT allowed-a.test:443 HTTP/1.1\r\nHost:\r\n allowed-a.test:443\r\n\r\n"},
		{"connect-space-before-colon-host", "CONNECT allowed-a.test:443 HTTP/1.1\r\nHost : allowed-a.test:443\r\n\r\n"},
		{"http-obs-fold-host", "GET http://allowed-a.test:80/x HTTP/1.1\r\nHost: allowed-a.test:80\r\n\tevil.example\r\n\r\n"},
		{"connect-scheme-query-at", "CONNECT http://allowed-a.test:443/path?k=x@SECRET_QUERY HTTP/1.1\r\nHost: http://allowed-a.test:443/path?k=x@SECRET_QUERY\r\n\r\n"},
		{"connect-scheme-malformed-proto", "CONNECT http://allowed-a.test:443/path?k=x@SECRET_QUERY BADPROTO\r\n\r\n"},
		{"connect-scheme-userinfo-and-query-at", "CONNECT http://user:SECRET_PASS@allowed-a.test:443/p?k=@SECRET_QUERY BADPROTO\r\n\r\n"},
	}
	for _, tc := range rawDenied {
		status := sendRawProxyReq(t, epA.ListenAddr, tc.raw)
		if status != http.StatusForbidden {
			t.Errorf("%s: got HTTP %d, want 403", tc.name, status)
		}
	}
	// Oversized request headers (>64 KiB) must return 431 and trigger zero DNS lookups.
	hugeHeaderReq := "CONNECT allowed-a.test:443 HTTP/1.1\r\nHost: allowed-a.test:443\r\nX-Pad: " + strings.Repeat("a", maxHeaderBytes+1024) + "\r\n\r\n"
	if status := sendRawProxyReq(t, epA.ListenAddr, hugeHeaderReq); status != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("oversized headers: got HTTP %d, want 431", status)
	}
	if res.CallCount() != dnsBefore {
		t.Fatalf("denied requests triggered %d DNS lookups (want 0)", res.CallCount()-dnsBefore)
	}

	// Verify Client B refuses Client A's host.
	if status := sendRawProxyReq(t, epB.ListenAddr, "CONNECT allowed-a.test:443 HTTP/1.1\r\nHost: allowed-a.test:443\r\n\r\n"); status != http.StatusForbidden {
		t.Fatalf("client B should reject client A host, got HTTP %d", status)
	}

	// 5. Blocked-event recording & S-20 secret hygiene.
	eventsA := proxy.BlockedEvents("client-a")
	if len(eventsA) != len(rawDenied) {
		t.Fatalf("expected %d blocked events for client-a, got %d", len(rawDenied), len(eventsA))
	}
	for _, ev := range proxy.BlockedEvents("") {
		if ev.Target == "http:" {
			t.Fatalf("blocked event logged bare scheme instead of host:port: %+v", ev)
		}
		blob := ev.ClientID + "|" + ev.Target + "|" + ev.Reason
		for _, secret := range []string{"SECRET_PASS", "SECRET_QUERY", "SECRET_AUTH", "SECRET_PROXY", "SECRET_BODY"} {
			if strings.Contains(blob, secret) {
				t.Fatalf("blocked event leaked secret %q: %+v", secret, ev)
			}
		}
	}
	cbMu.Lock()
	cbCount := len(cbEvents)
	cbMu.Unlock()
	if cbCount != len(rawDenied)+1 {
		t.Fatalf("observer callback count = %d, want %d", cbCount, len(rawDenied)+1)
	}
}

func TestAntiSSRFAndIPv6Guard(t *testing.T) {
	blockedIPs := []struct {
		name string
		ips  []net.IPAddr
	}{
		{"loopback-v4", []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}},
		{"rfc1918-10", []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}},
		{"rfc1918-172", []net.IPAddr{{IP: net.ParseIP("172.16.0.1")}}},
		{"rfc1918-192", []net.IPAddr{{IP: net.ParseIP("192.168.1.1")}}},
		{"link-local-v4", []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}},
		{"cgnat", []net.IPAddr{{IP: net.ParseIP("100.64.0.1")}}},
		{"unspecified-v4", []net.IPAddr{{IP: net.ParseIP("0.0.0.0")}}},
		{"multicast-v4", []net.IPAddr{{IP: net.ParseIP("224.0.0.1")}}},
		{"loopback-v6", []net.IPAddr{{IP: net.ParseIP("::1")}}},
		{"ula-v6", []net.IPAddr{{IP: net.ParseIP("fc00::1")}}},
		{"link-local-v6", []net.IPAddr{{IP: net.ParseIP("fe80::1")}}},
		{"v4-mapped-loopback", []net.IPAddr{{IP: net.ParseIP("::ffff:127.0.0.1")}}},
		{"v4-mapped-metadata", []net.IPAddr{{IP: net.ParseIP("::ffff:169.254.169.254")}}},
		{"public-ipv6-blocked-by-default", []net.IPAddr{{IP: net.ParseIP("2606:2800:220:1:248:1893:25c8:1946")}}},
		{"mixed-public-and-private-rebinding", []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("127.0.0.1")}}},
		{"zoned-nat64-v6", []net.IPAddr{{IP: net.ParseIP("64:ff9b::1"), Zone: "eth0"}}},
		{"zoned-link-local-v6", []net.IPAddr{{IP: net.ParseIP("fe80::1"), Zone: "eth0"}}},
		{"zoned-public-v6", []net.IPAddr{{IP: net.ParseIP("2606:2800:220:1:248:1893:25c8:1946"), Zone: "eth0"}}},
		{"mixed-public-v4-and-zoned-v6", []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("64:ff9b::1"), Zone: "eth0"}}},
	}

	var dialCalled atomic.Int32
	res := &stubResolver{records: map[string][]net.IPAddr{}}
	proxy := NewProxy(ProxyConfig{
		DefaultBindHost: "127.0.0.1",
		Resolver:        res,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCalled.Add(1)
			return nil, errors.New("dial must not be called")
		},
	})
	defer proxy.Close(context.Background())

	ep, err := proxy.SetClient("ssrf-client", []string{"target.test:443", "target.test:80"}, "")
	if err != nil {
		t.Fatalf("SetClient: %v", err)
	}

	for _, tc := range blockedIPs {
		res.mu.Lock()
		res.records["target.test"] = tc.ips
		res.mu.Unlock()
		if status := sendRawProxyReq(t, ep.ListenAddr, "CONNECT target.test:443 HTTP/1.1\r\nHost: target.test:443\r\n\r\n"); status != http.StatusForbidden {
			t.Errorf("%s (CONNECT): got HTTP %d, want 403", tc.name, status)
		}
		if status := sendRawProxyReq(t, ep.ListenAddr, "GET http://target.test:80/ HTTP/1.1\r\nHost: target.test:80\r\n\r\n"); status != http.StatusForbidden {
			t.Errorf("%s (HTTP): got HTTP %d, want 403", tc.name, status)
		}
	}
	if dialCalled.Load() != 0 {
		t.Fatalf("dial called %d times for blocked IPs (want 0)", dialCalled.Load())
	}

	// Dual-stack public IPv4 + public IPv6 should select the public IPv4 when AllowIPv6=false.
	res.mu.Lock()
	res.records["target.test"] = []net.IPAddr{
		{IP: net.ParseIP("2606:2800:220:1:248:1893:25c8:1946")},
		{IP: net.ParseIP("93.184.216.34")},
	}
	res.mu.Unlock()
	addr, reason, status := proxy.resolveTargetIP(context.Background(), "target.test:443")
	if status != http.StatusOK || addr != "93.184.216.34:443" {
		t.Fatalf("dual-stack resolution failed: addr=%q reason=%q status=%d", addr, reason, status)
	}

	// Zoned IPv6 must always fail closed with ReasonPrivateIPBlocked even when AllowIPv6=true.
	for _, raw := range []string{"64:ff9b::1%eth0", "fe80::1%eth0", "2606:2800:220:1:248:1893:25c8:1946%eth0"} {
		reason, ok := CheckResolvedIP(netip.MustParseAddr(raw), true)
		if ok || reason != ReasonPrivateIPBlocked {
			t.Fatalf("CheckResolvedIP(%q, true) = (%q, %v), want (%q, false)", raw, reason, ok, ReasonPrivateIPBlocked)
		}
	}
	v6Proxy := NewProxy(ProxyConfig{DefaultBindHost: "127.0.0.1", AllowIPv6: true, Resolver: res})
	defer v6Proxy.Close(context.Background())
	res.mu.Lock()
	res.records["target.test"] = []net.IPAddr{{IP: net.ParseIP("64:ff9b::1"), Zone: "eth0"}}
	res.mu.Unlock()
	if addr, reason, status := v6Proxy.resolveTargetIP(context.Background(), "target.test:443"); status != http.StatusForbidden || reason != ReasonPrivateIPBlocked || addr != "" {
		t.Fatalf("zoned IPv6 under AllowIPv6=true = (%q, %q, %d), want 403 %s", addr, reason, status, ReasonPrivateIPBlocked)
	}
}

func TestProxyURLAndEnvFormatting(t *testing.T) {
	env, err := ClientProxyEnv("172.18.0.2:3128")
	if err != nil {
		t.Fatalf("ClientProxyEnv: %v", err)
	}
	wantURL := "http://172.18.0.2:3128"
	for _, k := range []string{"ACF_EGRESS_PROXY", "HTTP_PROXY", "HTTPS_PROXY"} {
		if env[k] != wantURL {
			t.Fatalf("%s = %q, want %q", k, env[k], wantURL)
		}
		if strings.HasSuffix(env[k], "/") {
			t.Fatalf("%s must not have trailing slash: %q", k, env[k])
		}
		u, err := url.Parse(env[k])
		if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			t.Fatalf("%s incompatible with factory-helper parseProxyAddr: %q", k, env[k])
		}
	}
	if env["NO_PROXY"] != "127.0.0.1,localhost" {
		t.Fatalf("NO_PROXY = %q", env["NO_PROXY"])
	}

	for _, bad := range []string{"", "172.18.0.2:3128/", "user@172.18.0.2:3128", "172.18.0.2:0", "172.18.0.2:70000", " 172.18.0.2:3128", "bad%zz:3128", "foo\\bar:3128", "[fe80::1%eth0]:3128", "bad[host]:3128"} {
		if _, err := FormatProxyURL(bad); err == nil {
			t.Errorf("expected FormatProxyURL(%q) to fail", bad)
		}
	}
}

func TestControlServerLifecycleAndRingBuffer(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "acf-eg-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "c.sock")

	proxy := NewProxy(ProxyConfig{DefaultBindHost: "127.0.0.1", MaxBlockedEvents: 3})
	ctrl, err := NewControlServer(sockPath, proxy)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	fi, err := os.Stat(sockPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("control socket mode = %v (err=%v), want 0600", fi.Mode().Perm(), err)
	}

	cli := NewControlClient(sockPath)
	ctx := context.Background()

	h, err := cli.Health(ctx)
	if err != nil || !h.OK || h.Clients != 0 {
		t.Fatalf("Health: %+v err=%v", h, err)
	}

	ep, err := cli.SetClient(ctx, "acme", []string{"api.anthropic.com:443"}, "")
	if err != nil || ep.ClientID != "acme" || ep.ListenAddr == "" {
		t.Fatalf("SetClient: %+v err=%v", ep, err)
	}

	// Bad update fails closed and retains prior allowlist.
	if _, err := cli.SetClient(ctx, "acme", []string{"1.2.3.4:443"}, ""); err == nil {
		t.Fatalf("expected bad SetClient update to fail")
	}
	list, err := cli.Clients(ctx)
	if err != nil || len(list) != 1 || len(list[0].Allowlist) != 1 || list[0].Allowlist[0] != "api.anthropic.com:443" {
		t.Fatalf("prior policy not preserved: %+v err=%v", list, err)
	}

	// Trigger 5 blocked events to verify ring buffer capacity = 3.
	for i := 1; i <= 5; i++ {
		target := fmt.Sprintf("blocked-%d.example:443", i)
		if status := sendRawProxyReq(t, ep.ListenAddr, fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)); status != http.StatusForbidden {
			t.Fatalf("expected 403 for %s, got %d", target, status)
		}
	}
	evs, err := cli.BlockedEvents(ctx, "acme")
	if err != nil || len(evs) != 3 {
		t.Fatalf("expected 3 ring-buffered events, got %+v err=%v", evs, err)
	}
	if evs[0].Target != "blocked-3.example:443" || evs[2].Target != "blocked-5.example:443" {
		t.Fatalf("unexpected ring buffer order: %+v", evs)
	}

	if err := cli.RemoveClient(ctx, "acme"); err != nil {
		t.Fatalf("RemoveClient: %v", err)
	}
	if err := cli.RemoveClient(ctx, "acme"); err == nil {
		t.Fatalf("expected second RemoveClient to fail")
	}

	shutCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := errors.Join(ctrl.Close(shutCtx), proxy.Close(shutCtx)); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(sockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected control socket removed on Close, stat err=%v", err)
	}
}

func TestConcurrentConnectTunnelsAndGracefulShutdown(t *testing.T) {
	tlsUp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer tlsUp.Close()
	tlsUpAddr := strings.TrimPrefix(tlsUp.URL, "https://")

	res := &stubResolver{records: map[string][]net.IPAddr{
		"concurrent.test": {{IP: net.ParseIP("93.184.216.34")}},
	}}
	proxy := NewProxy(ProxyConfig{
		DefaultBindHost: "127.0.0.1",
		Resolver:        res,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, tlsUpAddr)
		},
	})
	ep, err := proxy.SetClient("conc", []string{"concurrent.test:443"}, "")
	if err != nil {
		t.Fatalf("SetClient: %v", err)
	}
	proxyURL, _ := FormatProxyURL(ep.ListenAddr)
	pu, _ := url.Parse(proxyURL)

	var wg sync.WaitGroup
	errCh := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cli := &http.Client{
				Transport: &http.Transport{
					Proxy:             http.ProxyURL(pu),
					DisableKeepAlives: true,
					TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
				},
				Timeout: 5 * time.Second,
			}
			resp, err := cli.Get("https://concurrent.test:443/")
			if err != nil {
				errCh <- err
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				errCh <- fmt.Errorf("status %d", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent tunnel failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := proxy.Close(ctx); err != nil {
		t.Fatalf("proxy.Close: %v", err)
	}
	// Listener must be closed after shutdown.
	if conn, err := net.DialTimeout("tcp", ep.ListenAddr, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatalf("listener %s still accepting after Close", ep.ListenAddr)
	}
}

func TestSanitizeTargetForLog(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"http://user:SECRET@evil.test:443/path?k=@LEAK", "evil.test:443"},
		{"https://evil.test:443/a/b?token=foo@LEAK", "evil.test:443"},
		{"http://evil.test:443", "evil.test:443"},
		{"user:p@ss@evil.test:443/path?x=@LEAK", "evil.test:443"},
		{"/relative?redirect=http://user:SECRET@evil.test", ""},
		{"evil.test:443#frag@LEAK", "evil.test:443"},
		{"evil.test:443\tfoo@LEAK", "evil.test:443"},
	}
	for _, tc := range cases {
		if got := sanitizeTargetForLog(tc.raw); got != tc.want {
			t.Errorf("sanitizeTargetForLog(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestBindAddressFailClosed(t *testing.T) {
	noDefault := NewProxy(ProxyConfig{})
	defer noDefault.Close(context.Background())
	if _, err := noDefault.SetClient("client-a", []string{"example.com:443"}, ""); !errors.Is(err, ErrInvalidBindAddr) {
		t.Fatalf("expected ErrInvalidBindAddr when DefaultBindHost and listenAddr omitted, got %v", err)
	}

	for _, badDefault := range []string{"0.0.0.0", "::", "::ffff:0.0.0.0", "localhost"} {
		p := NewProxy(ProxyConfig{DefaultBindHost: badDefault})
		if _, err := p.SetClient("client-a", []string{"example.com:443"}, ""); !errors.Is(err, ErrInvalidBindAddr) {
			t.Errorf("DefaultBindHost=%q: got %v, want ErrInvalidBindAddr", badDefault, err)
		}
		_ = p.Close(context.Background())
	}

	badAddrs := []string{
		"0.0.0.0:0",
		"0.0.0.0:3128",
		"[::]:0",
		"[::]:3128",
		":0",
		":3128",
		"[::ffff:0.0.0.0]:3128",
		"0:3128",
		"[fe80::1%eth0]:3128",
		"localhost:3128",
		"127.0.0.1:70000",
		"127.0.0.1:080",
	}
	for _, addr := range badAddrs {
		if _, err := noDefault.SetClient("client-a", []string{"example.com:443"}, addr); !errors.Is(err, ErrInvalidBindAddr) {
			t.Errorf("SetClient listenAddr=%q: got %v, want ErrInvalidBindAddr", addr, err)
		}
	}
}

func TestSetClientRebind(t *testing.T) {
	proxy := NewProxy(ProxyConfig{DefaultBindHost: "127.0.0.1"})
	defer proxy.Close(context.Background())

	ep1, err := proxy.SetClient("rebind-a", []string{"first.test:443"}, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("initial SetClient: %v", err)
	}

	// Failed rebind must keep existing listener and policy active.
	if _, err := proxy.SetClient("rebind-a", []string{"second.test:443"}, "0.0.0.0:0"); !errors.Is(err, ErrInvalidBindAddr) {
		t.Fatalf("expected wildcard rebind to fail with ErrInvalidBindAddr, got %v", err)
	}
	if status := sendRawProxyReq(t, ep1.ListenAddr, "CONNECT second.test:443 HTTP/1.1\r\nHost: second.test:443\r\n\r\n"); status != http.StatusForbidden {
		t.Fatalf("existing listener should still enforce prior policy, got %d", status)
	}

	// Reserve an ephemeral port, release it, and rebind to it explicitly.
	probeLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe listen: %v", err)
	}
	newAddr := probeLn.Addr().String()
	_ = probeLn.Close()

	ep2, err := proxy.SetClient("rebind-a", []string{"second.test:443"}, newAddr)
	if err != nil {
		t.Fatalf("rebind SetClient: %v", err)
	}
	if ep2.ListenAddr != newAddr || ep2.ListenAddr == ep1.ListenAddr {
		t.Fatalf("unexpected rebind addr: got %s, want %s (old %s)", ep2.ListenAddr, newAddr, ep1.ListenAddr)
	}
	if conn, err := net.DialTimeout("tcp", ep1.ListenAddr, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatalf("old listener %s still open after rebind", ep1.ListenAddr)
	}
	if status := sendRawProxyReq(t, ep2.ListenAddr, "CONNECT first.test:443 HTTP/1.1\r\nHost: first.test:443\r\n\r\n"); status != http.StatusForbidden {
		t.Fatalf("new listener should reject old allowlist entry, got %d", status)
	}
}

func TestClientListenerTrackConnAfterShutdown(t *testing.T) {
	proxy := NewProxy(ProxyConfig{DefaultBindHost: "127.0.0.1"})
	defer proxy.Close(context.Background())

	ep, err := proxy.SetClient("race-a", []string{"example.com:443"}, "")
	if err != nil {
		t.Fatalf("SetClient: %v", err)
	}
	proxy.mu.Lock()
	cl := proxy.clients["race-a"]
	proxy.mu.Unlock()

	// Hold an active connection open while shutting down to exercise concurrent shutdown + trackConn.
	openConn, err := net.DialTimeout("tcp", ep.ListenAddr, time.Second)
	if err != nil {
		t.Fatalf("dial active conn: %v", err)
	}
	defer openConn.Close()

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := cl.shutdown(shutCtx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}

	c1, c2 := net.Pipe()
	defer c2.Close()
	if cl.trackConn(c1) {
		t.Fatalf("trackConn must return false after shutdown")
	}
	_ = c2.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 1)
	if _, err := c2.Read(buf); err == nil {
		t.Fatalf("expected peer closed after trackConn rejected conn")
	}
}

func TestControlServerErrorPaths(t *testing.T) {
	proxy := NewProxy(ProxyConfig{DefaultBindHost: "127.0.0.1"})
	defer proxy.Close(context.Background())

	if _, err := NewControlServer("", proxy); err == nil {
		t.Fatalf("expected error for empty socket path")
	}
	if _, err := NewControlServer("/tmp/unused.sock", nil); err == nil {
		t.Fatalf("expected error for nil proxy")
	}

	sockDir, err := os.MkdirTemp("/tmp", "acf-egerr-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	regularFile := filepath.Join(sockDir, "not-a-socket")
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewControlServer(regularFile, proxy); err == nil {
		t.Fatalf("expected NewControlServer to refuse overwriting non-socket file")
	}

	sockPath := filepath.Join(sockDir, "c.sock")
	ctrl, err := NewControlServer(sockPath, proxy)
	if err != nil {
		t.Fatalf("NewControlServer: %v", err)
	}
	defer ctrl.Close(context.Background())

	hc := &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", sockPath)
			},
		},
		Timeout: 3 * time.Second,
	}
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		want   int
	}{
		{"health-post", http.MethodPost, "/v1/health", "", http.StatusMethodNotAllowed},
		{"clients-post", http.MethodPost, "/v1/clients", "", http.StatusMethodNotAllowed},
		{"events-post", http.MethodPost, "/v1/events", "", http.StatusMethodNotAllowed},
		{"client-post", http.MethodPost, "/v1/clients/acme", "", http.StatusMethodNotAllowed},
		{"client-empty-id", http.MethodGet, "/v1/clients/", "", http.StatusNotFound},
		{"client-nested-path", http.MethodPut, "/v1/clients/a/b", `{}`, http.StatusNotFound},
		{"client-bad-json", http.MethodPut, "/v1/clients/acme", `{bad`, http.StatusBadRequest},
		{"client-unknown-field", http.MethodPut, "/v1/clients/acme", `{"allowlist":["example.com:443"],"extra":1}`, http.StatusBadRequest},
		{"events-invalid-client", http.MethodGet, "/v1/events?client=INVALID", "", http.StatusBadRequest},
		{"delete-invalid-client", http.MethodDelete, "/v1/clients/INVALID", "", http.StatusBadRequest},
		{"delete-missing-client", http.MethodDelete, "/v1/clients/missing", "", http.StatusNotFound},
	}
	for _, tc := range cases {
		req, err := http.NewRequest(tc.method, "http://egress"+tc.path, strings.NewReader(tc.body))
		if err != nil {
			t.Fatalf("%s: NewRequest: %v", tc.name, err)
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatalf("%s: Do: %v", tc.name, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s: got HTTP %d, want %d", tc.name, resp.StatusCode, tc.want)
		}
	}
}

func sendRawProxyReq(t *testing.T, proxyAddr, rawReq string) int {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy %s: %v", proxyAddr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, rawReq); err != nil {
		t.Fatalf("write raw proxy req: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read proxy response: %v", err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}
