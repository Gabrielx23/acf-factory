package terminals

import (
	"bytes"
	"context"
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

type eofTTY struct {
	mu     sync.Mutex
	pr     *io.PipeReader
	pw     *io.PipeWriter
	writes int
}

func newEOFTTY() *eofTTY {
	pr, pw := io.Pipe()
	return &eofTTY{pr: pr, pw: pw}
}

func (e *eofTTY) Read(p []byte) (int, error) { return e.pr.Read(p) }
func (e *eofTTY) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.writes++
	return len(p), nil
}
func (e *eofTTY) Close() error {
	_ = e.pw.Close()
	return e.pr.Close()
}

type eofRuntime struct{ tty *eofTTY }

func (r eofRuntime) AttachContainerTTY(context.Context, string) (io.ReadWriteCloser, error) {
	return r.tty, nil
}
func (eofRuntime) ResizeContainerTTY(context.Context, string, int, int) error { return nil }

func TestTTYEOFDetachesAndBackpressureDisconnects(t *testing.T) {
	tty := newEOFTTY()
	mgr := NewManager(eofRuntime{tty: tty}, Options{MaxViewerBytes: 16, ThrottleInterval: time.Millisecond})
	defer mgr.Close()
	if err := mgr.Attach(context.Background(), "s-eof", "ctr-1"); err != nil {
		t.Fatal(err)
	}
	s := mgr.get("s-eof")
	if s == nil {
		t.Fatal("expected attached session")
	}
	// Concurrent tty writes must be race-free under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				s.writeTTY([]byte("x"))
			}
		}()
	}
	wg.Wait()

	// Backpressure: viewer buffer cap exceeded closes queue and conn instead of silent drop.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	ws := newWSConn(c1, nil, 1024, 16)
	if !ws.enqueue(bytes.Repeat([]byte("a"), 12)) {
		t.Fatal("expected first enqueue to succeed")
	}
	if ws.enqueue(bytes.Repeat([]byte("b"), 12)) {
		t.Fatal("expected overflow enqueue to fail closed")
	}
	ws.closeQueueAndConn()

	// Closing TTY EOF detaches the session automatically.
	_ = tty.pw.Close()
	deadline := time.Now().Add(2 * time.Second)
	for mgr.get("s-eof") != nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if mgr.get("s-eof") != nil {
		t.Fatal("expected session to detach on TTY EOF")
	}
}

func TestReconnectWithLargeScrollbackOverMaxViewerBytes(t *testing.T) {
	rt := newFakeRuntime()
	tty := newFakeTTY()
	rt.ttys["ctr-big"] = tty
	mgr := NewManager(rt, Options{MaxViewerBytes: 1 << 20, MaxBatchBytes: 32 * 1024, ThrottleInterval: 2 * time.Millisecond})
	defer mgr.Close()

	if err := mgr.Attach(context.Background(), "s-big", "ctr-big"); err != nil {
		t.Fatal(err)
	}
	// Write 10,000 lines totaling > 1.2 MB (exceeds defaultMaxViewerBytes = 1 MB).
	pad := strings.Repeat("x", 120)
	var expected bytes.Buffer
	for i := 1; i <= DefaultScrollbackLines; i++ {
		line := fmt.Sprintf("line-%05d %s\n", i, pad)
		expected.WriteString(line)
	}
	if expected.Len() <= defaultMaxViewerBytes {
		t.Fatalf("expected scrollback > %d bytes, got %d", defaultMaxViewerBytes, expected.Len())
	}
	go func() {
		_, _ = tty.outW.Write(expected.Bytes())
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sb, _ := mgr.Scrollback("s-big")
		if len(sb) == expected.Len() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sb, _ := mgr.Scrollback("s-big"); len(sb) != expected.Len() {
		t.Fatalf("scrollback len = %d, want %d", len(sb), expected.Len())
	}

	const tok = "secret-tok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uHost := r.Host
		mgr.Handler(HandlerConfig{BoundAddr: uHost, Token: tok, AllowedOrigin: "http://" + uHost}).ServeHTTP(w, r)
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	ws, status := dialWS(t, srv.URL, "s-big", u.Host, "http://"+u.Host, "Bearer "+tok, "")
	if status != http.StatusSwitchingProtocols || ws == nil {
		t.Fatalf("expected HTTP 101 on reconnect with >1MB scrollback, got %d", status)
	}
	defer ws.close()

	var got bytes.Buffer
	for got.Len() < expected.Len() {
		op, payload, err := ws.readFrame(3 * time.Second)
		if err != nil {
			t.Fatalf("readFrame failed after %d/%d bytes: %v", got.Len(), expected.Len(), err)
		}
		if op != opBinary {
			t.Fatalf("unexpected opcode %d", op)
		}
		got.Write(payload)
	}
	if !bytes.Equal(got.Bytes(), expected.Bytes()) {
		t.Fatalf("replayed scrollback mismatch: got %d bytes, want %d bytes", got.Len(), expected.Len())
	}

	// Verify subsequent live output arrives in order after the streamed scrollback.
	const liveMsg = "LIVE-AFTER-RECONNECT\n"
	_, _ = tty.outW.Write([]byte(liveMsg))
	var live bytes.Buffer
	for !strings.Contains(live.String(), liveMsg) {
		op, payload, err := ws.readFrame(2 * time.Second)
		if err != nil {
			t.Fatalf("readFrame for live output failed: %v", err)
		}
		if op == opBinary {
			live.Write(payload)
		}
	}
}
