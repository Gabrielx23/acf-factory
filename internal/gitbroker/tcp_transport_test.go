package gitbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/audit"
)

func TestLoopbackTCPTransportIsolation(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "acf-gb-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	auditStore, err := audit.Open(t.TempDir())
	if err != nil {
		t.Fatalf("audit.Open: %v", err)
	}
	defer func() { _ = auditStore.Close() }()
	b, err := New(sockDir, Options{Audit: auditStore, EnableLoopbackTCP: true})
	if err != nil {
		t.Fatalf("New(EnableLoopbackTCP): %v", err)
	}
	defer func() { _ = b.Close() }()

	if b.tcpLn == nil || !strings.HasPrefix(b.tcpLn.Addr().String(), "127.0.0.1:") {
		t.Fatalf("expected listener strictly bound to 127.0.0.1, got %v", b.tcpLn)
	}
	if b.tcpPort <= 0 {
		t.Fatalf("tcpPort = %d, want > 0", b.tcpPort)
	}

	rootA := realTempDir(t)
	rootB := realTempDir(t)
	epA, err := b.StartSession(context.Background(), SessionSpec{SessionID: "sess-a", ClientID: "client-a", ClientRoot: rootA})
	if err != nil {
		t.Fatalf("StartSession A: %v", err)
	}
	epB, err := b.StartSession(context.Background(), SessionSpec{SessionID: "sess-b", ClientID: "client-b", ClientRoot: rootB})
	if err != nil {
		t.Fatalf("StartSession B: %v", err)
	}
	if epA.SocketPath != "" || epB.SocketPath != "" {
		t.Fatalf("expected empty SocketPath in loopback TCP mode, got A=%q B=%q", epA.SocketPath, epB.SocketPath)
	}
	if epA.TCPPort <= 0 || epA.TCPPort != epB.TCPPort || epA.TCPPort != b.tcpPort {
		t.Fatalf("unexpected TCP ports: A=%d B=%d broker=%d", epA.TCPPort, epB.TCPPort, b.tcpPort)
	}

	postWith := func(sessID, tok, host, origin string) (int, Response) {
		body, _ := json.Marshal(Request{Tool: "gh", Args: []string{"pr", "merge", "1"}, Cwd: "/work"})
		req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/v1/sessions/%s/exec", epA.TCPPort, sessID), bytes.NewReader(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST tcp broker: %v", err)
		}
		defer resp.Body.Close()
		var br Response
		_ = json.NewDecoder(resp.Body).Decode(&br)
		return resp.StatusCode, br
	}
	post := func(sessID, tok string) (int, Response) { return postWith(sessID, tok, "", "") }

	// Valid session A token (both direct loopback Host and factory-helper "broker" Host) reaches broker policy (403).
	if code, br := post("sess-a", epA.Token); code != http.StatusForbidden || !strings.Contains(br.Error, "gh") {
		t.Fatalf("valid session A token = HTTP %d err=%q, want 403 policy denial", code, br.Error)
	}
	if code, br := postWith("sess-a", epA.Token, "broker", ""); code != http.StatusForbidden || !strings.Contains(br.Error, "gh") {
		t.Fatalf("valid session A token with Host: broker = HTTP %d err=%q, want 403 policy denial", code, br.Error)
	}
	// Missing token, wrong token, unknown session ID, and cross-session token all fail closed with 401.
	for _, tc := range []struct {
		name, sess, tok string
	}{
		{"missing token", "sess-a", ""},
		{"wrong token", "sess-a", "bad-token"},
		{"unknown session", "sess-missing", epA.Token},
		{"cross-session token A->B", "sess-b", epA.Token},
		{"cross-session token B->A", "sess-a", epB.Token},
	} {
		if code, _ := post(tc.sess, tc.tok); code != http.StatusUnauthorized {
			t.Errorf("%s: got HTTP %d, want 401", tc.name, code)
		}
	}
	// Origin header and unexpected Host header are rejected with 403.
	if code, br := postWith("sess-a", epA.Token, "", "https://evil.test"); code != http.StatusForbidden || br.Error != ErrForbidden.Error() {
		t.Errorf("origin header: got HTTP %d err=%q, want 403 %q", code, br.Error, ErrForbidden.Error())
	}
	if code, br := postWith("sess-a", epA.Token, "evil.test", ""); code != http.StatusForbidden || br.Error != ErrForbidden.Error() {
		t.Errorf("foreign host: got HTTP %d err=%q, want 403 %q", code, br.Error, ErrForbidden.Error())
	}

	events, err := auditStore.Query(context.Background(), audit.Filter{Kind: audit.KindBrokerDecision, Limit: 50})
	if err != nil {
		t.Fatalf("auditStore.Query: %v", err)
	}
	var sawUnknown, sawOrigin, sawHost bool
	for _, ev := range events {
		if ev.SessionID == "sess-missing" && ev.Details["decision"] == "deny" {
			sawUnknown = true
		}
		if strings.Contains(ev.Summary, "origin") && ev.Details["decision"] == "deny" {
			sawOrigin = true
		}
		if strings.Contains(ev.Summary, "host") && ev.Details["decision"] == "deny" {
			sawHost = true
		}
	}
	if !sawUnknown || !sawOrigin || !sawHost {
		t.Fatalf("missing audit events: sawUnknown=%v sawOrigin=%v sawHost=%v (events=%+v)", sawUnknown, sawOrigin, sawHost, events)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if b.tcpPort != 0 || b.tcpLn != nil {
		t.Fatalf("expected tcpPort=0 and tcpLn=nil after Close, got port=%d ln=%v", b.tcpPort, b.tcpLn)
	}
}

func realTempDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	r, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(r); err != nil || !fi.IsDir() {
		t.Fatalf("not a dir: %s", r)
	}
	return r
}
