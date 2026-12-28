package terminals

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeTTY struct {
	outR *io.PipeReader
	outW *io.PipeWriter
	inR  *io.PipeReader
	inW  *io.PipeWriter

	mu     sync.Mutex
	closed bool
}

func newFakeTTY() *fakeTTY {
	outR, outW := io.Pipe()
	inR, inW := io.Pipe()
	return &fakeTTY{outR: outR, outW: outW, inR: inR, inW: inW}
}

func (f *fakeTTY) Read(p []byte) (int, error)  { return f.outR.Read(p) }
func (f *fakeTTY) Write(p []byte) (int, error) { return f.inW.Write(p) }

func (f *fakeTTY) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	_ = f.outR.Close()
	_ = f.outW.Close()
	_ = f.inR.Close()
	_ = f.inW.Close()
	return nil
}

func (f *fakeTTY) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

type resizeCall struct {
	containerID string
	cols, rows  int
}

type fakeRuntime struct {
	mu          sync.Mutex
	ttys        map[string]*fakeTTY
	resizes     []resizeCall
	attachCalls int
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{ttys: make(map[string]*fakeTTY)}
}

func (r *fakeRuntime) AttachContainerTTY(_ context.Context, containerID string) (io.ReadWriteCloser, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attachCalls++
	tty, ok := r.ttys[containerID]
	if !ok {
		return nil, fmt.Errorf("unknown container %s", containerID)
	}
	return tty, nil
}

func (r *fakeRuntime) ResizeContainerTTY(_ context.Context, containerID string, cols, rows int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resizes = append(r.resizes, resizeCall{containerID: containerID, cols: cols, rows: rows})
	return nil
}

func (r *fakeRuntime) getResizes() []resizeCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]resizeCall(nil), r.resizes...)
}

type testWSClient struct {
	conn net.Conn
	br   *bufio.Reader
}

func dialWS(t *testing.T, baseURL, sessionID, host, origin, authHeader, cookie string) (*testWSClient, int) {
	t.Helper()
	u, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", u.Host, err)
	}
	var hdrs strings.Builder
	fmt.Fprintf(&hdrs, "GET /api/terminals/%s/ws HTTP/1.1\r\n", sessionID)
	fmt.Fprintf(&hdrs, "Host: %s\r\n", host)
	if origin != "" {
		fmt.Fprintf(&hdrs, "Origin: %s\r\n", origin)
	}
	if authHeader != "" {
		fmt.Fprintf(&hdrs, "Authorization: %s\r\n", authHeader)
	}
	if cookie != "" {
		fmt.Fprintf(&hdrs, "Cookie: %s\r\n", cookie)
	}
	hdrs.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	if _, err := conn.Write([]byte(hdrs.String())); err != nil {
		_ = conn.Close()
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	req, _ := http.NewRequest(http.MethodGet, baseURL, nil)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read handshake response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		return nil, resp.StatusCode
	}
	const wantAccept = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	if got := resp.Header.Get("Sec-WebSocket-Accept"); got != wantAccept {
		_ = conn.Close()
		t.Fatalf("Sec-WebSocket-Accept = %q, want %q", got, wantAccept)
	}
	return &testWSClient{conn: conn, br: br}, resp.StatusCode
}

func (c *testWSClient) sendMasked(op byte, payload []byte) error {
	var hdr [14]byte
	hdr[0] = 0x80 | op
	hlen := 2
	n := len(payload)
	if n < 126 {
		hdr[1] = 0x80 | byte(n)
	} else if n <= 65535 {
		hdr[1], hlen = 0x80|126, 4
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
	} else {
		hdr[1], hlen = 0x80|127, 10
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	copy(hdr[hlen:hlen+4], mask[:])
	hlen += 4
	if _, err := c.conn.Write(hdr[:hlen]); err != nil {
		return err
	}
	if n > 0 {
		masked := make([]byte, n)
		for i := range payload {
			masked[i] = payload[i] ^ mask[i%4]
		}
		_, err := c.conn.Write(masked)
		return err
	}
	return nil
}

func (c *testWSClient) readFrame(timeout time.Duration) (byte, []byte, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := uint64(hdr[1] & 0x7F)
	if n == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if n == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		n = binary.BigEndian.Uint64(ext[:])
	}
	payload := make([]byte, int(n))
	if _, err := io.ReadFull(c.br, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0] & 0x0F, payload, nil
}

func (c *testWSClient) close() { _ = c.conn.Close() }

func TestRingBufferCapAndReplay(t *testing.T) {
	rb := NewRingBuffer(DefaultScrollbackLines)
	for i := 1; i <= 10050; i++ {
		rb.Write([]byte(fmt.Sprintf("line-%05d\n", i)))
	}
	rb.Write([]byte("prompt> "))

	if got := rb.LineCount(); got != DefaultScrollbackLines {
		t.Fatalf("LineCount() = %d, want %d", got, DefaultScrollbackLines)
	}
	snap := string(rb.Bytes())
	if strings.Contains(snap, "line-00050\n") {
		t.Fatalf("expected line-00050 to be evicted")
	}
	if !strings.HasPrefix(snap, "line-00051\n") {
		t.Fatalf("expected snapshot to start with line-00051, got %q", snap[:min(len(snap), 32)])
	}
	if !strings.HasSuffix(snap, "line-10050\nprompt> ") {
		t.Fatalf("expected trailing partial prompt, got %q", snap[max(0, len(snap)-32):])
	}
}

func TestStreamIsolationAndScrollbackReplay(t *testing.T) {
	rt := newFakeRuntime()
	ttyA, ttyB := newFakeTTY(), newFakeTTY()
	rt.ttys["ctr-a"] = ttyA
	rt.ttys["ctr-b"] = ttyB

	mgr := NewManager(rt, Options{ThrottleInterval: 5 * time.Millisecond})
	defer func() { _ = mgr.Close() }()

	if err := mgr.Attach(context.Background(), "sess-a", "ctr-a"); err != nil {
		t.Fatalf("attach A: %v", err)
	}
	if err := mgr.Attach(context.Background(), "sess-b", "ctr-b"); err != nil {
		t.Fatalf("attach B: %v", err)
	}

	_, _ = ttyA.outW.Write([]byte("hello-from-A\n"))
	_, _ = ttyB.outW.Write([]byte("hello-from-B\n"))

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		sbA, _ := mgr.Scrollback("sess-a")
		sbB, _ := mgr.Scrollback("sess-b")
		if bytes.Contains(sbA, []byte("hello-from-A")) && bytes.Contains(sbB, []byte("hello-from-B")) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	const token = "secret-token-123"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	origin := "http://" + bound

	wsA, code := dialWS(t, srv.URL, "sess-a", bound, origin, "Bearer "+token, "")
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("dial A status = %d, want 101", code)
	}
	defer wsA.close()

	wsB, code := dialWS(t, srv.URL, "sess-b", bound, origin, "", authCookieName+"="+token)
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("dial B status = %d, want 101", code)
	}
	defer wsB.close()

	_, frameA, err := wsA.readFrame(time.Second)
	if err != nil || !bytes.Contains(frameA, []byte("hello-from-A")) || bytes.Contains(frameA, []byte("hello-from-B")) {
		t.Fatalf("wsA replay mismatch: err=%v frame=%q", err, frameA)
	}
	_, frameB, err := wsB.readFrame(time.Second)
	if err != nil || !bytes.Contains(frameB, []byte("hello-from-B")) || bytes.Contains(frameB, []byte("hello-from-A")) {
		t.Fatalf("wsB replay mismatch: err=%v frame=%q", err, frameB)
	}

	// Verify stdin isolation: input on A only reaches ttyA.
	if err := wsA.sendMasked(opBinary, []byte("cmd-A\n")); err != nil {
		t.Fatalf("send A: %v", err)
	}
	buf := make([]byte, 32)
	n, err := ttyA.inR.Read(buf)
	if err != nil || string(buf[:n]) != "cmd-A\n" {
		t.Fatalf("ttyA stdin = %q, err=%v", buf[:n], err)
	}
	if _, err := ttyB.outW.Write([]byte("more-B\n")); err != nil {
		t.Fatalf("write ttyB: %v", err)
	}
	_, liveB, err := wsB.readFrame(time.Second)
	if err != nil || !bytes.Contains(liveB, []byte("more-B")) {
		t.Fatalf("wsB live frame = %q, err=%v", liveB, err)
	}

	// Closing wsA must NOT close ttyA or drop scrollback.
	wsA.close()
	time.Sleep(20 * time.Millisecond)
	if ttyA.isClosed() {
		t.Fatalf("ttyA should stay open after browser WS closes")
	}
}

func TestSecurityOriginHostTokenRejection(t *testing.T) {
	rt := newFakeRuntime()
	rt.ttys["ctr-1"] = newFakeTTY()
	mgr := NewManager(rt, Options{})
	defer func() { _ = mgr.Close() }()
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("attach: %v", err)
	}

	const token = "valid-token"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	origin := "http://" + bound

	cases := []struct {
		name       string
		host       string
		origin     string
		authHeader string
		wantCode   int
	}{
		{"wrong host", "evil.example:7337", origin, "Bearer " + token, http.StatusForbidden},
		{"missing origin", bound, "", "Bearer " + token, http.StatusForbidden},
		{"wrong origin", bound, "http://evil.example", "Bearer " + token, http.StatusForbidden},
		{"missing token", bound, origin, "", http.StatusUnauthorized},
		{"wrong token", bound, origin, "Bearer wrong", http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, code := dialWS(t, srv.URL, "sess-1", tc.host, tc.origin, tc.authHeader, "")
			if ws != nil {
				ws.close()
			}
			if code != tc.wantCode {
				t.Fatalf("%s: status = %d, want %d", tc.name, code, tc.wantCode)
			}
		})
	}
}

func TestMirroredInputOwnershipAndResize(t *testing.T) {
	rt := newFakeRuntime()
	tty := newFakeTTY()
	rt.ttys["ctr-1"] = tty
	mgr := NewManager(rt, Options{ThrottleInterval: 5 * time.Millisecond})
	defer func() { _ = mgr.Close() }()
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("attach: %v", err)
	}

	const token = "tok"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	origin := "http://" + bound

	ws1, _ := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, "")
	defer ws1.close()
	ws2, _ := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, "")
	defer ws2.close()

	// ws2 connected last so ws2 owns input; ws1 input must be ignored until ws1 focuses.
	_ = ws1.sendMasked(opBinary, []byte("from-1\n"))
	_ = ws2.sendMasked(opBinary, []byte("from-2\n"))
	buf := make([]byte, 32)
	n, err := tty.inR.Read(buf)
	if err != nil || string(buf[:n]) != "from-2\n" {
		t.Fatalf("expected only ws2 input, got %q (err=%v)", buf[:n], err)
	}

	// Switch focus to ws1 and send resize.
	_ = ws1.sendMasked(opText, []byte(`{"type":"focus"}`))
	time.Sleep(20 * time.Millisecond)
	_ = ws1.sendMasked(opText, []byte(`{"type":"resize","cols":120,"rows":40}`))
	_ = ws1.sendMasked(opText, []byte(`{"type":"resize","cols":-1,"rows":40}`))

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && len(rt.getResizes()) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	resizes := rt.getResizes()
	if len(resizes) != 1 || resizes[0].cols != 120 || resizes[0].rows != 40 {
		t.Fatalf("resizes = %+v, want [{ctr-1 120 40}]", resizes)
	}
}

func TestOutputThrottlingCoalescesBurst(t *testing.T) {
	rt := newFakeRuntime()
	tty := newFakeTTY()
	rt.ttys["ctr-1"] = tty
	mgr := NewManager(rt, Options{
		ThrottleInterval: 40 * time.Millisecond,
		MaxBatchBytes:    64 * 1024,
	})
	defer func() { _ = mgr.Close() }()
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("attach: %v", err)
	}

	const token = "tok"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	ws, _ := dialWS(t, srv.URL, "sess-1", bound, "http://"+bound, "Bearer "+token, "")
	defer ws.close()

	// Rapidly write 20 chunks; coalescing should combine them into far fewer frames.
	for i := 0; i < 20; i++ {
		_, _ = tty.outW.Write([]byte(fmt.Sprintf("chunk-%02d\n", i)))
	}

	var combined bytes.Buffer
	frames := 0
	for frames < 20 {
		_, payload, err := ws.readFrame(150 * time.Millisecond)
		if err != nil {
			break
		}
		frames++
		combined.Write(payload)
		if strings.Contains(combined.String(), "chunk-19\n") {
			break
		}
	}
	if !strings.Contains(combined.String(), "chunk-19\n") {
		t.Fatalf("missing final chunk in coalesced output: %q", combined.String())
	}
	if frames >= 20 {
		t.Fatalf("expected coalescing (<20 frames), got %d frames", frames)
	}
}

func TestAttachValidation(t *testing.T) {
	mgrNil := NewManager(nil, Options{})
	if err := mgrNil.Attach(context.Background(), "s1", "c1"); !errors.Is(err, ErrNilRuntime) {
		t.Fatalf("nil runtime Attach() = %v, want ErrNilRuntime", err)
	}
	rt := newFakeRuntime()
	rt.ttys["ctr-1"] = newFakeTTY()
	mgr := NewManager(rt, Options{})
	defer func() { _ = mgr.Close() }()

	if err := mgr.Attach(context.Background(), " ", "ctr-1"); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("empty session Attach() = %v, want ErrInvalidSession", err)
	}
	if err := mgr.Attach(context.Background(), "sess-1", ""); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("empty container Attach() = %v, want ErrInvalidSession", err)
	}
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("valid Attach() = %v", err)
	}
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); !errors.Is(err, ErrSessionAlreadyAttached) {
		t.Fatalf("duplicate Attach() = %v, want ErrSessionAlreadyAttached", err)
	}
}

func TestDetachAndCloseDisconnectViewersAndRejectUpgrade(t *testing.T) {
	rt := newFakeRuntime()
	rt.ttys["ctr-1"] = newFakeTTY()
	rt.ttys["ctr-2"] = newFakeTTY()
	mgr := NewManager(rt, Options{})
	defer func() { _ = mgr.Close() }()
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("attach 1: %v", err)
	}
	if err := mgr.Attach(context.Background(), "sess-2", "ctr-2"); err != nil {
		t.Fatalf("attach 2: %v", err)
	}

	const token = "tok"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	origin := "http://" + bound

	ws1, code := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, "")
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("dial sess-1 = %d, want 101", code)
	}
	defer ws1.close()

	if err := mgr.Detach("sess-1"); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	if _, _, err := ws1.readFrame(time.Second); err == nil {
		t.Fatalf("expected ws1 to be disconnected after Detach")
	}
	if wsRetry, code := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, ""); code != http.StatusNotFound {
		if wsRetry != nil {
			wsRetry.close()
		}
		t.Fatalf("dial after Detach = %d, want 404", code)
	}

	ws2, code := dialWS(t, srv.URL, "sess-2", bound, origin, "Bearer "+token, "")
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("dial sess-2 = %d, want 101", code)
	}
	defer ws2.close()
	_ = mgr.Close()
	if _, _, err := ws2.readFrame(time.Second); err == nil {
		t.Fatalf("expected ws2 to be disconnected after Close")
	}
	if wsRetry, code := dialWS(t, srv.URL, "sess-2", bound, origin, "Bearer "+token, ""); code != http.StatusNotFound {
		if wsRetry != nil {
			wsRetry.close()
		}
		t.Fatalf("dial after Close = %d, want 404", code)
	}
}

func TestMirroredDisconnectPromotesRemainingAndTextInput(t *testing.T) {
	rt := newFakeRuntime()
	tty := newFakeTTY()
	rt.ttys["ctr-1"] = tty
	mgr := NewManager(rt, Options{})
	defer func() { _ = mgr.Close() }()
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("attach: %v", err)
	}

	const token = "tok"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	origin := "http://" + bound
	ws1, _ := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, "")
	defer ws1.close()
	ws2, _ := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, "")

	// Disconnect active viewer ws2; ws1 must be promoted and able to send {"type":"input"}.
	ws2.close()
	gotCh := make(chan string, 16)
	go func() {
		buf := make([]byte, 64)
		for {
			n, err := tty.inR.Read(buf)
			if n > 0 {
				gotCh <- string(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	deadline := time.After(time.Second)
	for {
		_ = ws1.sendMasked(opText, []byte(`{"type":"input","data":"hi\n"}`))
		select {
		case got := <-gotCh:
			if strings.Contains(got, "hi\n") {
				return
			}
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			t.Fatalf("expected ws1 to be promoted to active input after ws2 disconnect")
		}
	}
}

func TestSecurityEmptyTokenAndDuplicateHeaders(t *testing.T) {
	rt := newFakeRuntime()
	rt.ttys["ctr-1"] = newFakeTTY()
	mgr := NewManager(rt, Options{})
	defer func() { _ = mgr.Close() }()
	_ = mgr.Attach(context.Background(), "sess-1", "ctr-1")

	const bound = "127.0.0.1:7337"
	const origin = "http://" + bound

	// Empty Token must fail closed even with a matching Authorization header.
	req := httptest.NewRequest(http.MethodGet, "/api/terminals/sess-1/ws", nil)
	req.Host = bound
	req.Header.Set("Origin", origin)
	req.Header.Set("Authorization", "Bearer ")
	rec := httptest.NewRecorder()
	mgr.Handler(HandlerConfig{BoundAddr: bound, Token: ""}).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty config token status = %d, want 401", rec.Code)
	}

	// Duplicate Origin header must fail closed (403).
	reqDupOrigin := httptest.NewRequest(http.MethodGet, "/api/terminals/sess-1/ws", nil)
	reqDupOrigin.Host = bound
	reqDupOrigin.Header.Add("Origin", origin)
	reqDupOrigin.Header.Add("Origin", origin)
	reqDupOrigin.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	mgr.Handler(HandlerConfig{BoundAddr: bound, Token: "secret"}).ServeHTTP(rec, reqDupOrigin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("duplicate Origin status = %d, want 403", rec.Code)
	}

	// Duplicate Authorization header must fail closed (401).
	reqDupAuth := httptest.NewRequest(http.MethodGet, "/api/terminals/sess-1/ws", nil)
	reqDupAuth.Host = bound
	reqDupAuth.Header.Set("Origin", origin)
	reqDupAuth.Header.Add("Authorization", "Bearer secret")
	reqDupAuth.Header.Add("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	mgr.Handler(HandlerConfig{BoundAddr: bound, Token: "secret"}).ServeHTTP(rec, reqDupAuth)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("duplicate Authorization status = %d, want 401", rec.Code)
	}
}

func TestRFC6455InvalidFrameRejection(t *testing.T) {
	rt := newFakeRuntime()
	rt.ttys["ctr-1"] = newFakeTTY()
	mgr := NewManager(rt, Options{})
	defer func() { _ = mgr.Close() }()
	_ = mgr.Attach(context.Background(), "sess-1", "ctr-1")

	const token = "tok"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	origin := "http://" + bound

	cases := []struct {
		name  string
		frame []byte
	}{
		{"unmasked", []byte{0x81, 0x01, 'a'}},
		{"non-zero RSV", []byte{0xC1, 0x81, 0, 0, 0, 0, 'a'}},
		{"fragmented control", []byte{0x09, 0x80, 0, 0, 0, 0}},
		{"oversized ping", append([]byte{0x89, 0x80 | 126, 0, 126, 0, 0, 0, 0}, make([]byte, 126)...)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, code := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, "")
			if code != http.StatusSwitchingProtocols {
				t.Fatalf("dial status = %d, want 101", code)
			}
			defer ws.close()
			_, _ = ws.conn.Write(tc.frame)
			op, _, err := ws.readFrame(time.Second)
			if err == nil && op != opClose {
				t.Fatalf("%s: expected server to close connection on invalid frame, got op=%d", tc.name, op)
			}
			if err == nil && op == opClose {
				if _, _, err := ws.readFrame(time.Second); err == nil {
					t.Fatalf("%s: expected EOF/error after close frame", tc.name)
				}
			}
		})
	}
}

func TestNegativeOptionsAndConnectionHeaderList(t *testing.T) {
	rb := NewRingBuffer(-5)
	rb.Write([]byte("hello\nworld\n"))
	if rb.LineCount() != 2 || string(rb.Bytes()) != "hello\nworld\n" {
		t.Fatalf("unexpected ring buffer state: count=%d bytes=%q", rb.LineCount(), rb.Bytes())
	}

	rt := newFakeRuntime()
	rt.ttys["ctr-1"] = newFakeTTY()
	mgr := NewManager(rt, Options{ScrollbackLines: -1, ThrottleInterval: -1, MaxBatchBytes: -1, MaxInputBytes: -1})
	defer func() { _ = mgr.Close() }()
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); !errors.Is(err, ErrSessionAlreadyAttached) {
		t.Fatalf("duplicate Attach err = %v, want ErrSessionAlreadyAttached", err)
	}
	rt.mu.Lock()
	attachCalls := rt.attachCalls
	rt.mu.Unlock()
	if attachCalls != 1 {
		t.Fatalf("AttachContainerTTY calls = %d, want 1", attachCalls)
	}

	const token = "tok"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("Connection")
		r.Header.Add("Connection", "keep-alive")
		r.Header.Add("Connection", "Upgrade")
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	ws, code := dialWS(t, srv.URL, "sess-1", bound, "http://"+bound, "Bearer "+token, "")
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("dial with split Connection headers status = %d, want 101", code)
	}
	ws.close()
}

func TestViewerConnectDuringThrottleWindowNoDuplicate(t *testing.T) {
	rt := newFakeRuntime()
	tty := newFakeTTY()
	rt.ttys["ctr-1"] = tty
	mgr := NewManager(rt, Options{
		ThrottleInterval: 150 * time.Millisecond,
		MaxBatchBytes:    64 * 1024,
	})
	defer func() { _ = mgr.Close() }()
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("attach: %v", err)
	}

	const token = "tok"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	origin := "http://" + bound

	ws1, code := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, "")
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("dial ws1 = %d, want 101", code)
	}
	defer ws1.close()

	readUntil := func(c *testWSClient, target string) string {
		var buf bytes.Buffer
		for !strings.Contains(buf.String(), target) {
			_, payload, err := c.readFrame(time.Second)
			if err != nil {
				t.Fatalf("readFrame error before %q: %v (got %q)", target, err, buf.String())
			}
			buf.Write(payload)
		}
		return buf.String()
	}

	// Prime lastFlush so the next write stays buffered in s.pending within ThrottleInterval.
	if _, err := tty.outW.Write([]byte("prime-chunk\n")); err != nil {
		t.Fatalf("write prime: %v", err)
	}
	got1Prefix := readUntil(ws1, "prime-chunk\n")

	if _, err := tty.outW.Write([]byte("buffered-chunk\n")); err != nil {
		t.Fatalf("write buffered: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if sb, _ := mgr.Scrollback("sess-1"); bytes.Contains(sb, []byte("buffered-chunk\n")) {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if sb, _ := mgr.Scrollback("sess-1"); !bytes.Contains(sb, []byte("buffered-chunk\n")) {
		t.Fatalf("scrollback missing buffered-chunk: %q", sb)
	}
	s := mgr.get("sess-1")
	s.mu.Lock()
	pendingLen := len(s.pending)
	s.mu.Unlock()
	if pendingLen == 0 {
		t.Fatalf("expected non-empty s.pending within ThrottleInterval")
	}

	// Connect ws2 while buffered-chunk is buffered in s.pending within ThrottleInterval.
	ws2, code := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, "")
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("dial ws2 = %d, want 101", code)
	}
	defer ws2.close()

	// Wait past ThrottleInterval, then send a final chunk to bound the read.
	time.Sleep(180 * time.Millisecond)
	if _, err := tty.outW.Write([]byte("final-chunk\n")); err != nil {
		t.Fatalf("write final: %v", err)
	}

	got1 := got1Prefix + readUntil(ws1, "final-chunk\n")
	got2 := readUntil(ws2, "final-chunk\n")
	const want = "prime-chunk\nbuffered-chunk\nfinal-chunk\n"
	if got1 != want {
		t.Fatalf("ws1 stream = %q, want %q", got1, want)
	}
	if got2 != want {
		t.Fatalf("ws2 stream = %q, want %q (duplicate output)", got2, want)
	}
}

func TestClientInitiatedCloseHandshake(t *testing.T) {
	rt := newFakeRuntime()
	tty := newFakeTTY()
	rt.ttys["ctr-1"] = tty
	mgr := NewManager(rt, Options{ThrottleInterval: 5 * time.Millisecond})
	defer func() { _ = mgr.Close() }()
	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("attach: %v", err)
	}

	const token = "tok"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	ws, code := dialWS(t, srv.URL, "sess-1", bound, "http://"+bound, "Bearer "+token, "")
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("dial = %d, want 101", code)
	}
	defer ws.close()

	if err := ws.sendMasked(opClose, nil); err != nil {
		t.Fatalf("send opClose: %v", err)
	}
	op, _, err := ws.readFrame(time.Second)
	if err != nil {
		t.Fatalf("readFrame close response: %v", err)
	}
	if op != opClose {
		t.Fatalf("first response op = %d, want opClose (%d)", op, opClose)
	}
	if op2, payload2, err := ws.readFrame(time.Second); err == nil {
		t.Fatalf("expected EOF/error after single opClose frame, got op=%d payload=%q", op2, payload2)
	}

	// Verify wsConn.writeFrame rejects writes after opClose.
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close(); _ = c2.Close() }()
	go func() { _, _ = io.Copy(io.Discard, c2) }()
	wc := &wsConn{conn: c1}
	if err := wc.writeFrame(opClose, nil); err != nil {
		t.Fatalf("first opClose writeFrame: %v", err)
	}
	if err := wc.writeFrame(opClose, nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("second opClose writeFrame = %v, want io.ErrClosedPipe", err)
	}
	if err := wc.writeFrame(opBinary, []byte("after-close")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("opBinary after close = %v, want io.ErrClosedPipe", err)
	}
}

func TestRingBufferSplitsOversizedNewlineLessWrite(t *testing.T) {
	rb := NewRingBuffer(10)
	data := make([]byte, 150*1024)
	for i := range data {
		data[i] = byte('a' + (i % 26))
	}
	rb.Write(data)

	if got := rb.LineCount(); got != 2 {
		t.Fatalf("LineCount() = %d, want 2", got)
	}
	for i := 0; i < rb.LineCount(); i++ {
		if n := len(rb.lines[(rb.head+i)%rb.limit]); n != 64*1024 {
			t.Fatalf("entry %d len = %d, want %d", i, n, 64*1024)
		}
	}
	if !bytes.Equal(rb.Bytes(), data) {
		t.Fatalf("ring buffer bytes mismatch: got %d bytes, want %d", len(rb.Bytes()), len(data))
	}

	// Also verify newline at >= 64 KB boundary splits cleanly and clears partial.
	rb2 := NewRingBuffer(10)
	lineWithNL := append(bytes.Repeat([]byte("x"), 64*1024), '\n')
	rb2.Write(lineWithNL)
	if rb2.LineCount() != 2 || rb2.partial != nil || !bytes.Equal(rb2.Bytes(), lineWithNL) {
		t.Fatalf("newline at 64KB boundary: count=%d partial=%v equal=%v", rb2.LineCount(), rb2.partial != nil, bytes.Equal(rb2.Bytes(), lineWithNL))
	}
}

func TestDiagnosticLoggingNeverLeaksToken(t *testing.T) {
	const token = "super-secret-token-value-12345"
	var (
		mu   sync.Mutex
		logs []string
	)
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
	}

	rt := newFakeRuntime()
	tty := newFakeTTY()
	rt.ttys["ctr-1"] = tty
	mgr := NewManager(rt, Options{Logf: logf})
	defer func() { _ = mgr.Close() }()

	if err := mgr.Attach(context.Background(), "sess-1", "ctr-1"); err != nil {
		t.Fatalf("attach: %v", err)
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := strings.TrimPrefix(srv.URL, "http://")
		mgr.Handler(HandlerConfig{BoundAddr: bound, Token: token}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	bound := strings.TrimPrefix(srv.URL, "http://")
	origin := "http://" + bound

	// 401 unauthorized (wrong token).
	if ws, code := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer wrong-token", ""); code != http.StatusUnauthorized {
		if ws != nil {
			ws.close()
		}
		t.Fatalf("wrong token status = %d, want 401", code)
	}
	// 404 missing session (valid token).
	if ws, code := dialWS(t, srv.URL, "missing", bound, origin, "Bearer "+token, ""); code != http.StatusNotFound {
		if ws != nil {
			ws.close()
		}
		t.Fatalf("missing session status = %d, want 404", code)
	}
	// 101 connect + close.
	ws, code := dialWS(t, srv.URL, "sess-1", bound, origin, "Bearer "+token, "")
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("valid dial status = %d, want 101", code)
	}
	_ = ws.sendMasked(opClose, nil)
	_, _, _ = ws.readFrame(time.Second)
	ws.close()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		joined := strings.Join(logs, "\n")
		mu.Unlock()
		if strings.Contains(joined, "ws closed session=sess-1") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()

	for _, want := range []string{
		"terminals: attached session=sess-1 container=ctr-1",
		"terminals: ws 401 unauthorized",
		"terminals: ws 404 session not found",
		"terminals: ws 101 connected session=sess-1",
		"terminals: ws closed session=sess-1",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("logs missing %q;\ngot:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, token) || strings.Contains(joined, "wrong-token") {
		t.Fatalf("logs leaked auth token!\ngot:\n%s", joined)
	}
}
