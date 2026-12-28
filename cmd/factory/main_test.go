package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

func TestValidateLoopbackAddr(t *testing.T) {
	for _, tc := range []struct{ in, wantNet, wantAddr string }{
		{"127.0.0.1:0", "tcp4", "127.0.0.1:0"},
		{"127.0.0.1:7337", "tcp4", "127.0.0.1:7337"},
		{"[::1]:7337", "tcp6", "[::1]:7337"},
	} {
		if netw, got, err := validateLoopbackAddr(tc.in); err != nil || netw != tc.wantNet || got != tc.wantAddr {
			t.Errorf("validateLoopbackAddr(%q) = (%q,%q,%v); want (%q,%q,nil)", tc.in, netw, got, err, tc.wantNet, tc.wantAddr)
		}
	}
	for _, in := range []string{"0.0.0.0:7337", ":7337", "192.168.1.10:7337", "example.com:7337", "localhost:7337", "127.0.0.1:70000"} {
		if _, _, err := validateLoopbackAddr(in); err == nil {
			t.Errorf("validateLoopbackAddr(%q) succeeded; want error", in)
		}
	}
}

func TestResolveDataDir(t *testing.T) {
	for _, tc := range []struct{ flagVal, envVal, execPath, want string }{
		{"", "", "/opt/factory/bin/factory", filepath.Clean("/opt/factory/bin/data")},
		{"", "/var/lib/acf-factory", "/opt/factory/bin/factory", filepath.Clean("/var/lib/acf-factory")},
		{"/custom/data", "/var/lib/acf-factory", "/opt/factory/bin/factory", filepath.Clean("/custom/data")},
	} {
		if got, err := resolveDataDir(tc.flagVal, tc.envVal, tc.execPath); err != nil || got != tc.want {
			t.Errorf("resolveDataDir(%q,%q,%q) = (%q,%v); want %q", tc.flagVal, tc.envVal, tc.execPath, got, err, tc.want)
		}
	}
}

func TestEnsureAuthTokenLifecycle(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	tok1, err := ensureAuthToken(dataDir)
	if err != nil || len(tok1) != tokenBytes*2 {
		t.Fatalf("first ensureAuthToken = (%d chars, %v)", len(tok1), err)
	}
	if info, err := os.Stat(dataDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("data dir mode = %04o err=%v; want 0700", info.Mode().Perm(), err)
	}
	tokPath := filepath.Join(dataDir, authTokenFile)
	if info, err := os.Stat(tokPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("auth.token mode = %04o err=%v; want 0600", info.Mode().Perm(), err)
	}
	if tok2, err := ensureAuthToken(dataDir); err != nil || tok2 != tok1 {
		t.Fatalf("second ensureAuthToken = (%q, %v); want reuse", tok2, err)
	}
	if err := os.Chmod(tokPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureAuthToken(dataDir); err == nil {
		t.Fatal("expected error for 0644 auth.token permissions")
	}
}

func TestSecurityMiddleware(t *testing.T) {
	const bound = "127.0.0.1:7337"
	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	h := newFactoryHandler(bound, tok, func(context.Context) (runtime.EngineInfo, error) { return runtime.EngineInfo{}, nil }, nil)
	send := func(path, host, origin, bearer string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+bound+path, nil)
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := send("/?token=bad", "", "", "", nil); rec.Code != 401 || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("wrong query token = %d cookies=%d; want 401 and 0", rec.Code, len(rec.Result().Cookies()))
	}
	rec := send("/?token="+tok, "", "", "", nil)
	cookies := rec.Result().Cookies()
	if rec.Code != 303 || rec.Header().Get("Location") != "/" || len(cookies) != 1 ||
		!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" {
		t.Fatalf("bootstrap = %d loc=%q cookies=%+v", rec.Code, rec.Header().Get("Location"), cookies)
	}
	cookie := cookies[0]

	cases := []struct {
		name, path, host, origin, bearer string
		cookie                           *http.Cookie
		want                             int
	}{
		{"unauth health", "/api/health", "", "", "", nil, 401},
		{"unauth index", "/", "", "", "", nil, 401},
		{"wrong bearer", "/api/health", "", "", "wrong", nil, 401},
		{"valid bearer", "/api/health", "", "", tok, nil, 200},
		{"valid cookie health", "/api/health", "", "", "", cookie, 200},
		{"valid cookie index", "/", "", "", "", cookie, 200},
		{"foreign host", "/api/health", "evil.test", "", tok, nil, 403},
		{"foreign origin", "/api/health", "", "https://evil.test", "", cookie, 403},
		{"matching loopback origin", "/api/health", "", "http://" + bound, "", cookie, 200},
	}
	for _, tc := range cases {
		rec := send(tc.path, tc.host, tc.origin, tc.bearer, tc.cookie)
		if rec.Code != tc.want || strings.Contains(rec.Body.String(), tok) {
			t.Errorf("%s: status=%d want=%d (body must not leak token)", tc.name, rec.Code, tc.want)
		}
		if tc.name == "valid bearer" {
			var health map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil || health["status"] != "ok" {
				t.Errorf("health JSON = %q err=%v", rec.Body.String(), err)
			}
		}
	}
}

func TestRunServeLoopbackAndRefusal(t *testing.T) {
	var stderr bytes.Buffer
	if err := run(context.Background(), []string{"serve", "--addr", "0.0.0.0:7337"}, "", "/bin/factory", nil, io.Discard, &stderr); err == nil {
		t.Fatal("expected error for non-loopback --addr")
	}
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(ctx, []string{"serve", "--addr", "127.0.0.1:0", "--data-dir", t.TempDir()}, "", "/bin/factory", nil, pw, &stderr)
		_ = pw.Close()
	}()
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatalf("read startup URL: %v", err)
	}
	u, err := url.Parse(strings.TrimSpace(line))
	if err != nil || u.Scheme != "http" || !strings.HasPrefix(u.Host, "127.0.0.1:") || len(u.Query().Get("token")) != tokenBytes*2 {
		t.Fatalf("unexpected startup URL: %q", line)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve exited with error: %v", err)
	}
}

func TestEngineEndpoint(t *testing.T) {
	const bound, tok = "127.0.0.1:7337", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sample := runtime.EngineInfo{Kind: runtime.EngineDockerEngine, SocketPath: "/var/run/docker.sock", Version: "27.3.1", OS: "linux", Arch: "amd64", TotalMemory: 16000000000}
	cases := []struct {
		name string
		auth bool
		err  error
		code int
		want string
	}{
		{"unauth", false, nil, http.StatusUnauthorized, ""},
		{"available", true, nil, http.StatusOK, "available"},
		{"unavailable", true, fmt.Errorf("%w: none", runtime.ErrEngineUnavailable), http.StatusServiceUnavailable, "unavailable"},
		{"refused engine", true, fmt.Errorf("%w: colima", runtime.ErrUnsupportedEngine), http.StatusServiceUnavailable, "refused"},
		{"refused platform", true, fmt.Errorf("%w: win", runtime.ErrUnsupportedPlatform), http.StatusServiceUnavailable, "refused"},
	}
	for _, tc := range cases {
		r, rec := httptest.NewRequest("GET", "http://"+bound+"/api/engine", nil), httptest.NewRecorder()
		if tc.auth {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		newFactoryHandler(bound, tok, func(context.Context) (runtime.EngineInfo, error) { return sample, tc.err }, nil).ServeHTTP(rec, r)
		if rec.Code != tc.code {
			t.Fatalf("%s: status = %d; want %d (body=%s)", tc.name, rec.Code, tc.code, rec.Body.String())
		}
		if tc.want == "" {
			continue
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["status"] != tc.want {
			t.Fatalf("%s: body = %s err=%v; want status=%s", tc.name, rec.Body.String(), err, tc.want)
		}
		if tc.err == nil {
			if eng, ok := out["engine"].(map[string]any); !ok || eng["kind"] != string(runtime.EngineDockerEngine) {
				t.Fatalf("%s: engine payload = %v", tc.name, out["engine"])
			}
		} else if errMsg, ok := out["error"].(string); !ok || errMsg == "" {
			t.Fatalf("%s: missing or empty error string in %s", tc.name, rec.Body.String())
		}
	}
}

func TestAuditEndpoint(t *testing.T) {
	const bound, tok = "127.0.0.1:7337", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	store, err := audit.Open(t.TempDir())
	if err != nil {
		t.Fatalf("audit.Open: %v", err)
	}
	defer store.Close()

	ev1, err := store.Append(context.Background(), audit.Event{
		Kind: audit.KindSessionStart, ClientID: "client-a", Summary: "started",
	})
	if err != nil {
		t.Fatalf("Append 1: %v", err)
	}
	ev2, err := store.Append(context.Background(), audit.Event{
		Kind: audit.KindBrokerDecision, ClientID: "client-a", Summary: "allowed fetch",
	})
	if err != nil {
		t.Fatalf("Append 2: %v", err)
	}
	if _, err := store.Append(context.Background(), audit.Event{
		Kind: audit.KindACFStatusFlip, ClientID: "client-b", Summary: "flipped",
	}); err != nil {
		t.Fatalf("Append 3: %v", err)
	}

	h := newFactoryHandler(bound, tok, func(context.Context) (runtime.EngineInfo, error) { return runtime.EngineInfo{}, nil }, store)
	req := func(method, path, host, origin string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+bound+path, nil)
		if host != "" {
			r.Host = host
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if auth {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	if rec := req("GET", "/api/audit", "", "", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d; want 401", rec.Code)
	}
	if rec := req("GET", "/api/audit", "evil.test", "", true); rec.Code != http.StatusForbidden {
		t.Fatalf("foreign host status = %d; want 403", rec.Code)
	}
	if rec := req("GET", "/api/audit", "", "https://evil.test", true); rec.Code != http.StatusForbidden {
		t.Fatalf("foreign origin status = %d; want 403", rec.Code)
	}
	if rec := req("POST", "/api/audit", "", "", true); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/audit status = %d; want 405", rec.Code)
	}
	if rec := req("DELETE", "/api/audit", "", "", true); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /api/audit status = %d; want 405", rec.Code)
	}
	if rec := req("GET", "/api/audit?limit=bad", "", "", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad limit status = %d; want 400", rec.Code)
	}
	if rec := req("GET", "/api/audit?limit=0", "", "", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("zero limit status = %d; want 400", rec.Code)
	}
	if rec := req("GET", "/api/audit?before_id=-1", "", "", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad before_id status = %d; want 400", rec.Code)
	}
	if rec := req("GET", "/api/audit?before_id=0", "", "", true); rec.Code != http.StatusBadRequest {
		t.Fatalf("zero before_id status = %d; want 400", rec.Code)
	}

	nilHandler := newFactoryHandler(bound, tok, func(context.Context) (runtime.EngineInfo, error) { return runtime.EngineInfo{}, nil }, nil)
	nilReq := httptest.NewRequest("GET", "http://"+bound+"/api/audit", nil)
	nilReq.Header.Set("Authorization", "Bearer "+tok)
	nilRec := httptest.NewRecorder()
	nilHandler.ServeHTTP(nilRec, nilReq)
	if nilRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil auditStore status = %d; want 503", nilRec.Code)
	}

	rec := req("GET", fmt.Sprintf("/api/audit?client_id=client-a&before_id=%d&limit=5", ev2.ID+1), "", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/audit status = %d; want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var out struct {
		Events []audit.Event `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(out.Events) != 2 || out.Events[0].ID != ev2.ID || out.Events[1].ID != ev1.ID {
		t.Fatalf("events = %+v; want ids [%d %d]", out.Events, ev2.ID, ev1.ID)
	}

	kindRec := req("GET", "/api/audit?kind=broker.decision", "", "", true)
	if kindRec.Code != http.StatusOK {
		t.Fatalf("GET /api/audit?kind=broker.decision status = %d; want 200", kindRec.Code)
	}
	var kindOut struct {
		Events []audit.Event `json:"events"`
	}
	if err := json.Unmarshal(kindRec.Body.Bytes(), &kindOut); err != nil {
		t.Fatalf("decode kind response: %v", err)
	}
	if len(kindOut.Events) != 1 || kindOut.Events[0].ID != ev2.ID {
		t.Fatalf("kind events = %+v; want id [%d]", kindOut.Events, ev2.ID)
	}
}

func TestShouldEnableBrokerLoopbackTCP(t *testing.T) {
	cases := []struct {
		goos string
		kind runtime.EngineKind
		want bool
	}{
		{"darwin", runtime.EngineDockerDesktop, true},
		{"darwin", runtime.EngineDockerEngine, false},
		{"darwin", runtime.EnginePodman, false},
		{"darwin", "", false},
		{"linux", runtime.EngineDockerDesktop, false},
		{"linux", runtime.EngineDockerEngine, false},
		{"linux", runtime.EnginePodman, false},
		{"linux", "", false},
	}
	for _, tc := range cases {
		if got := shouldEnableBrokerLoopbackTCP(tc.goos, tc.kind); got != tc.want {
			t.Errorf("shouldEnableBrokerLoopbackTCP(%q, %q) = %v; want %v", tc.goos, tc.kind, got, tc.want)
		}
	}
}

func TestShouldAutoOpenBrowser(t *testing.T) {
	cases := []struct {
		name       string
		noOpenFlag bool
		bridgeBind bool
		envNoOpen  string
		want       bool
	}{
		{"default enabled", false, false, "", true},
		{"env false keeps enabled", false, false, "false", true},
		{"env zero keeps enabled", false, false, "0", true},
		{"flag disables", true, false, "", false},
		{"bridge bind disables", false, true, "", false},
		{"env 1 disables", false, false, "1", false},
		{"env true disables", false, false, "true", false},
		{"env TRUE trimmed disables", false, false, " TRUE ", false},
	}
	for _, tc := range cases {
		if got := shouldAutoOpenBrowser(tc.noOpenFlag, tc.bridgeBind, tc.envNoOpen); got != tc.want {
			t.Errorf("%s: shouldAutoOpenBrowser(%v, %v, %q) = %v; want %v", tc.name, tc.noOpenFlag, tc.bridgeBind, tc.envNoOpen, got, tc.want)
		}
	}

	origOpen := openBrowserFunc
	called := false
	openBrowserFunc = func(string) error {
		called = true
		return nil
	}
	t.Cleanup(func() { openBrowserFunc = origOpen })

	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	var stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(ctx, []string{"serve", "--addr", "127.0.0.1:0", "--data-dir", t.TempDir(), "--no-open"}, "", "/bin/factory", nil, pw, &stderr)
		_ = pw.Close()
	}()
	if _, err := bufio.NewReader(pr).ReadString('\n'); err != nil {
		t.Fatalf("read startup URL with --no-open: %v", err)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve --no-open exited with error: %v", err)
	}
	if called {
		t.Fatal("expected openBrowserFunc not to be called with --no-open")
	}
}
