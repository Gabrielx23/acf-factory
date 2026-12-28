package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

type memSecretStore struct {
	data map[string]map[string]string
}

func (m *memSecretStore) Set(_ context.Context, clientID, name, value string) error {
	if m.data[clientID] == nil {
		m.data[clientID] = map[string]string{}
	}
	m.data[clientID][name] = value
	return nil
}
func (m *memSecretStore) Get(_ context.Context, clientID, name string) (string, error) {
	v, ok := m.data[clientID][name]
	if !ok {
		return "", clients.ErrSecretNotFound
	}
	return v, nil
}
func (m *memSecretStore) Delete(_ context.Context, clientID, name string) error {
	if _, ok := m.data[clientID][name]; !ok {
		return clients.ErrSecretNotFound
	}
	delete(m.data[clientID], name)
	return nil
}
func (m *memSecretStore) ListNames(_ context.Context, clientID string) ([]string, error) {
	var out []string
	for k := range m.data[clientID] {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

func TestRemediationAPIRoutes(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(tmp, "data")
	homeDir := filepath.Join(tmp, "home")
	root := filepath.Join(tmp, "clients", "acme")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	cStore, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: homeDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cStore.Create(clients.Profile{
		ID: "acme", Name: "Acme", Root: root, DefaultHarness: clients.HarnessClaude,
		DefaultBaseImage: "img:1", Allowlist: clients.DefaultAllowlist(clients.HarnessClaude),
		LoginVolumes: map[clients.Harness]string{clients.HarnessClaude: "vol-acme"},
	}); err != nil {
		t.Fatal(err)
	}
	sec := &memSecretStore{data: map[string]map[string]string{}}
	rt := &stubSessionRuntime{}
	mgr, err := sessions.NewManager(cStore, rt, sessions.Options{Secrets: sec})
	if err != nil {
		t.Fatal(err)
	}
	h := newFactoryHandlerWithDeps("127.0.0.1:7337", tok, FactoryDeps{
		ClientStore:    cStore,
		SecretStore:    sec,
		SessionManager: mgr,
	})

	// Secrets CRUD never returns secret values.
	rec := doAPIReq(t, h, "POST", "/api/clients/acme/secrets", tok, map[string]string{"name": "API_TOKEN", "value": "super-secret"})
	if rec.Code != http.StatusCreated || slices.Contains([]string{rec.Body.String()}, "super-secret") {
		t.Fatalf("POST secret = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAPIReq(t, h, "GET", "/api/clients/acme/secrets", tok, nil)
	if rec.Code != http.StatusOK || !slices.Contains([]string{rec.Body.String()}, `{"names":["API_TOKEN"]}`+"\n") {
		t.Fatalf("GET secrets = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doAPIReq(t, h, "DELETE", "/api/clients/acme/secrets/API_TOKEN", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("DELETE secret = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := sec.Get(context.Background(), "acme", "API_TOKEN"); !errors.Is(err, clients.ErrSecretNotFound) {
		t.Fatalf("expected secret deleted, got %v", err)
	}

	// POST /api/sessions starts a session; restart on running returns 409.
	rec = doAPIReq(t, h, "POST", "/api/sessions", tok, map[string]any{"client_id": "acme", "ticket_id": "T-99"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/sessions = %d body=%s", rec.Code, rec.Body.String())
	}
	var started struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || started.Session.ID == "" {
		t.Fatalf("decode started session: %v body=%s", err, rec.Body.String())
	}
	if rec := doAPIReq(t, h, "POST", "/api/sessions/"+started.Session.ID+"/restart", tok, nil); rec.Code != http.StatusConflict {
		t.Fatalf("POST restart running session = %d, want 409", rec.Code)
	}

	// WebSocket route mounted (returns 503 when TerminalManager is nil, not 404 from SPA fallback).
	if rec := doAPIReq(t, h, "GET", "/api/terminals/"+started.Session.ID+"/ws", tok, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/terminals/{id}/ws = %d, want 503", rec.Code)
	}

	// resolveListenAddr keeps loopback validation strict even with bridgeBind=true.
	if netw, addr, err := resolveListenAddr("127.0.0.1:7337", true); err != nil || netw != "tcp4" || addr != "0.0.0.0:7337" {
		t.Fatalf("resolveListenAddr(bridge) = (%q,%q,%v)", netw, addr, err)
	}
	if _, _, err := resolveListenAddr("0.0.0.0:7337", true); err == nil {
		t.Fatal("expected resolveListenAddr to reject non-loopback canonical addr")
	}
}
