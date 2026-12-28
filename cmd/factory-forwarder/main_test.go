package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestVersionAndValidation(t *testing.T) {
	var out, errBuf bytes.Buffer
	if err := run(context.Background(), []string{"--version"}, func(string) string { return "" }, &out, &errBuf); err != nil {
		t.Fatalf("--version: %v", err)
	}
	if !strings.Contains(out.String(), "factory-helper") || !strings.Contains(out.String(), "factory-forwarder") {
		t.Fatalf("unexpected --version output: %q", out.String())
	}

	if err := run(context.Background(), []string{"--proxy", "bad", "--host-ports", "5432"}, func(string) string { return "" }, &out, &errBuf); err == nil {
		t.Fatal("expected error for invalid proxy")
	}
	for _, badHP := range []string{"0", "65536", "abc", "5432\r\n"} {
		if _, err := parseRules(badHP, ""); err == nil {
			t.Errorf("parseRules(%q, \"\") succeeded; want error", badHP)
		}
	}
	if _, err := parseRules("5432", "5432=db.example.com:5432"); err == nil {
		t.Fatal("duplicate local listen port must be rejected")
	}
	if _, err := parseRules("", "0.0.0.0:5432=db.example.com:5432"); err == nil {
		t.Fatal("non-loopback listen address must be rejected")
	}
	if _, err := parseRules("", ""); err == nil {
		t.Fatal("empty rules must be rejected")
	}
}

func TestForwarderHostPortsAndClearDownErrors(t *testing.T) {
	targetLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = targetLn.Close() })
	go func() {
		for {
			c, err := targetLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				b, _ := io.ReadAll(conn)
				_, _ = conn.Write(append([]byte("resp:"), b...))
			}(c)
		}
	}()

	var mode atomic.Int32 // 0=ok, 1=502 host down, 2=403 denied
	proxyLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxyLn.Close() })
	go func() {
		for {
			c, err := proxyLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				switch mode.Load() {
				case 1:
					_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nX-ACF-Egress-Reason: dial_failed\r\n\r\n")
					return
				case 2:
					_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nX-ACF-Egress-Reason: not_allowlisted\r\n\r\n")
					return
				}
				if req.Host != "host.acf.internal:"+strconv.Itoa(targetLn.Addr().(*net.TCPAddr).Port) && req.Host != targetLn.Addr().String() {
					_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\n\r\n")
					return
				}
				up, err := net.Dial("tcp4", targetLn.Addr().String())
				if err != nil {
					_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				defer up.Close()
				_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
				done := make(chan struct{})
				go func() { _, _ = io.Copy(up, conn); closeWrite(up); close(done) }()
				_, _ = io.Copy(conn, up)
				closeWrite(conn)
				<-done
			}(c)
		}
	}()

	hostPort := targetLn.Addr().(*net.TCPAddr).Port
	// Pick a free local port for --host-ports (using targetLn's port would collide on 127.0.0.1 in the same host namespace).
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	localPort := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	// Test --host-ports rule generation directly, and run forwarder with localPort=host.acf.internal:hostPort.
	hpRules, err := parseRules(strconv.Itoa(localPort), "")
	if err != nil || len(hpRules) != 1 || hpRules[0].target != "host.acf.internal:"+strconv.Itoa(localPort) {
		t.Fatalf("parseRules(--host-ports) = (%+v, %v)", hpRules, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	readyPath := filepath.Join(t.TempDir(), "fwd.ready")
	var out syncBuf
	var errBuf syncBuf
	doneFwd := make(chan error, 1)
	go func() {
		doneFwd <- run(ctx, []string{
			"--proxy", "http://" + proxyLn.Addr().String(),
			"--forward", strconv.Itoa(localPort) + "=host.acf.internal:" + strconv.Itoa(hostPort),
			"--ready-file", readyPath,
		}, func(string) string { return "" }, &out, &errBuf)
	}()

	listenAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort))
	var conn net.Conn
	for i := 0; i < 40; i++ {
		if conn, err = net.DialTimeout("tcp4", listenAddr, 200*time.Millisecond); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial forwarder: %v", err)
	}
	if b, rErr := os.ReadFile(readyPath); rErr != nil || !strings.Contains(string(b), "ready") {
		t.Fatalf("expected ready file %s to contain ready, got %q err=%v", readyPath, string(b), rErr)
	}
	_, _ = io.WriteString(conn, "hello-tcp")
	closeWrite(conn)
	got, err := io.ReadAll(conn)
	_ = conn.Close()
	if err != nil || string(got) != "resp:hello-tcp" {
		t.Fatalf("forwarder reply = (%q, %v), want resp:hello-tcp", string(got), err)
	}

	// Host service down (502) -> clear connection refused / host service down error on stderr.
	mode.Store(1)
	c2, err := net.DialTimeout("tcp4", listenAddr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c2.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = io.ReadAll(c2)
	_ = c2.Close()

	// Denied (403) -> clear egress denied error on stderr.
	mode.Store(2)
	c3, err := net.DialTimeout("tcp4", listenAddr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c3.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = io.ReadAll(c3)
	_ = c3.Close()

	// Proxy down -> clear forward-down error on stderr.
	_ = proxyLn.Close()
	c4, err := net.DialTimeout("tcp4", listenAddr, time.Second)
	if err == nil {
		_ = c4.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = io.ReadAll(c4)
		_ = c4.Close()
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		msg := errBuf.String()
		if strings.Contains(msg, "connection refused / host service down") &&
			strings.Contains(msg, "egress denied") &&
			strings.Contains(msg, "forward-down") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	msg := errBuf.String()
	for _, want := range []string{"connection refused / host service down", "egress denied", "forward-down"} {
		if !strings.Contains(msg, want) {
			t.Errorf("stderr missing %q; got:\n%s", want, msg)
		}
	}

	cancel()
	if err := <-doneFwd; err != nil {
		t.Fatalf("run shutdown err = %v", err)
	}
}
