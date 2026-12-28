//go:build security

package security

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// S-13: Local API binds strictly to 127.0.0.1, refuses non-loopback bind, enforces
// per-install auth token, Origin, and Host checks on HTTP and WebSocket endpoints.
func TestLocalAPIHardeningS13(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "factory")
	build := exec.Command("go", "build", "-o", bin, "./cmd/factory")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build factory binary: %v\n%s", err, string(out))
	}

	// Refuse non-loopback listen address.
	dataDir := filepath.Join(t.TempDir(), "data")
	refuseCmd := exec.Command(bin, "serve", "--addr", "0.0.0.0:7337", "--data-dir", dataDir)
	if out, err := refuseCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected non-loopback --addr to be refused, got output: %s", string(out))
	}

	// Start real factory binary on 127.0.0.1:0.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvCmd := exec.CommandContext(ctx, bin, "serve", "--addr", "127.0.0.1:0", "--data-dir", dataDir)
	stdout, err := srvCmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := srvCmd.Start(); err != nil {
		t.Fatalf("start factory serve: %v", err)
	}
	defer func() {
		cancel()
		_ = srvCmd.Wait()
	}()

	urlCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			urlCh <- strings.TrimSpace(sc.Text())
		}
	}()
	var startupURL string
	select {
	case startupURL = <-urlCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for factory serve startup URL")
	}
	baseURL, tok, ok := strings.Cut(startupURL, "/?token=")
	if !ok || !strings.HasPrefix(baseURL, "http://127.0.0.1:") || len(tok) < 32 {
		t.Fatalf("unexpected startup URL: %q", startupURL)
	}
	boundAddr := strings.TrimPrefix(baseURL, "http://")

	client := &http.Client{Timeout: 5 * time.Second}
	checkStatus := func(method, path, host, origin, bearer string, want int) {
		t.Helper()
		req, err := http.NewRequest(method, baseURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s (host=%q origin=%q auth=%v) = %d, want %d", method, path, host, origin, bearer != "", resp.StatusCode, want)
		}
	}

	checkStatus(http.MethodGet, "/api/health", "", "", "", http.StatusUnauthorized)
	checkStatus(http.MethodGet, "/api/health", "", "", "wrong-token", http.StatusUnauthorized)
	checkStatus(http.MethodGet, "/api/health", "evil.example", "", tok, http.StatusForbidden)
	checkStatus(http.MethodGet, "/api/health", "", "http://evil.example", tok, http.StatusForbidden)
	checkStatus(http.MethodGet, "/api/health", "", baseURL, tok, http.StatusOK)

	// WebSocket upgrade checks on /api/terminals/{id}/ws.
	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])
	checkWS := func(host, origin, bearer string, wantStatus string) {
		t.Helper()
		conn, err := net.DialTimeout("tcp4", boundAddr, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if host == "" {
			host = boundAddr
		}
		var req strings.Builder
		req.WriteString("GET /api/terminals/missing-sess/ws HTTP/1.1\r\n")
		req.WriteString("Host: " + host + "\r\n")
		req.WriteString("Connection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n")
		req.WriteString("Sec-WebSocket-Key: " + wsKey + "\r\n")
		if origin != "" {
			req.WriteString("Origin: " + origin + "\r\n")
		}
		if bearer != "" {
			req.WriteString("Authorization: Bearer " + bearer + "\r\n")
		}
		req.WriteString("\r\n")
		if _, err := conn.Write([]byte(req.String())); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(line, wantStatus) {
			t.Fatalf("WS response %q does not contain %q", strings.TrimSpace(line), wantStatus)
		}
	}

	checkWS("evil.example", baseURL, tok, "403")
	checkWS(boundAddr, "http://evil.example", tok, "403")
	checkWS(boundAddr, baseURL, "", "401")
	checkWS(boundAddr, baseURL, "wrong", "401")
	// Valid token + Host + Origin reaches terminal handler (404 because no session attached, or 503 if engine unavailable).
	conn, err := net.DialTimeout("tcp4", boundAddr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("GET /api/terminals/missing-sess/ws HTTP/1.1\r\nHost: " + boundAddr + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + wsKey + "\r\nOrigin: " + baseURL + "\r\nAuthorization: Bearer " + tok + "\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || (!strings.Contains(line, "404") && !strings.Contains(line, "503")) {
		t.Fatalf("valid WS auth expected 404/503, got %q err=%v", strings.TrimSpace(line), err)
	}
}
