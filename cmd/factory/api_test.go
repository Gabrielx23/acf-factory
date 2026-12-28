package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

type stubSessionRuntime struct {
	nextID int
}

func (s *stubSessionRuntime) EnsureClientResources(_ context.Context, spec runtime.ClientResourceSpec) (runtime.ClientResources, error) {
	return runtime.ClientResources{NetworkName: "net-" + spec.ClientID}, nil
}

func (s *stubSessionRuntime) EnsureEgressProxy(_ context.Context, _ runtime.EgressProxySpec) (string, error) {
	return "proxy-1", nil
}

func (s *stubSessionRuntime) ConfigureEgressClient(_ context.Context, _, clientID, _ string, _ []string) (runtime.EgressClientEndpoint, error) {
	return runtime.EgressClientEndpoint{ClientID: clientID, ListenAddr: "127.0.0.1:18080"}, nil
}

func (s *stubSessionRuntime) StartSessionContainer(_ context.Context, spec runtime.SessionContainerSpec) (runtime.SessionContainerInfo, error) {
	s.nextID++
	return runtime.SessionContainerInfo{
		ID:          "cid-" + spec.SessionID,
		Name:        "acf-" + spec.SessionID,
		ClientID:    spec.ClientID,
		SessionID:   spec.SessionID,
		Harness:     spec.Harness,
		NetworkName: spec.NetworkName,
		Running:     true,
		Status:      "running",
	}, nil
}

func (s *stubSessionRuntime) StopSessionContainer(_ context.Context, _ string) error { return nil }
func (s *stubSessionRuntime) ListSessionContainers(_ context.Context) ([]runtime.SessionContainerInfo, error) {
	return nil, nil
}
func (s *stubSessionRuntime) EngineMemorySnapshot(_ context.Context) (runtime.MemorySnapshot, error) {
	return runtime.MemorySnapshot{TotalBytes: 8 << 30, AvailableBytes: 8 << 30}, nil
}

func doAPIReq(t *testing.T, h http.Handler, method, path, tok string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:7337"+path, &buf)
	req.Host = "127.0.0.1:7337"
	req.Header.Set("Origin", "http://127.0.0.1:7337")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAPIAuthAndValidation(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(tmp, "data")
	homeDir := filepath.Join(tmp, "home")
	rootA := filepath.Join(tmp, "clients", "acme")
	if err := os.MkdirAll(filepath.Join(rootA, "api"), 0o755); err != nil {
		t.Fatal(err)
	}

	store, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: homeDir})
	if err != nil {
		t.Fatal(err)
	}
	auditStore, err := audit.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = auditStore.Close() }()

	mgr, err := sessions.NewManager(store, &stubSessionRuntime{}, sessions.Options{
		DataDir: dataDir,
		Audit:   auditStore,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.CloseAll(context.Background()) }()
	broker, err := gitbroker.New(filepath.Join(tmp, "broker"), gitbroker.Options{Audit: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = broker.Close() }()

	h := newFactoryHandlerWithDeps("127.0.0.1:7337", tok, FactoryDeps{
		DiscoverEngine: func(context.Context) (runtime.EngineInfo, error) {
			return runtime.EngineInfo{
				Kind:        runtime.EngineDockerDesktop,
				Version:     "27.1.0",
				OS:          "darwin",
				Arch:        "arm64",
				TotalMemory: 8 << 30,
			}, nil
		},
		AuditStore:     auditStore,
		ClientStore:    store,
		SessionManager: mgr,
		Broker:         broker,
		BlockedEvents: func(context.Context) ([]egress.BlockedEvent, error) {
			return []egress.BlockedEvent{{ClientID: "acme", Target: "evil.example:443", Reason: "not_in_allowlist"}}, nil
		},
	})

	// Unauthenticated requests are rejected on new routes.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/clients"},
		{"POST", "/api/clients"},
		{"GET", "/api/sessions"},
		{"GET", "/api/broker/pending"},
		{"GET", "/api/egress/blocked"},
	} {
		if rec := doAPIReq(t, h, tc.method, tc.path, "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without token = %d; want 401", tc.method, tc.path, rec.Code)
		}
	}

	// Engine endpoint includes defaults.
	rec := doAPIReq(t, h, "GET", "/api/engine", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/engine = %d body=%s", rec.Code, rec.Body.String())
	}
	var engResp struct {
		Status   string `json:"status"`
		Defaults struct {
			MemoryMB              int `json:"memory_mb"`
			MaxConcurrentSessions int `json:"max_concurrent_sessions"`
		} `json:"defaults"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &engResp); err != nil {
		t.Fatal(err)
	}
	if engResp.Status != "available" || engResp.Defaults.MemoryMB != clients.DefaultMemoryMB || engResp.Defaults.MaxConcurrentSessions != sessions.DefaultMaxConcurrentSessions {
		t.Fatalf("unexpected /api/engine payload: %+v", engResp)
	}

	// Create invalid client -> 400.
	if rec := doAPIReq(t, h, "POST", "/api/clients", tok, map[string]any{"id": "BAD ID"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/clients invalid = %d; want 400", rec.Code)
	}

	// Create valid client -> 201.
	profile := clients.Profile{
		ID:               "acme",
		Name:             "Acme Corp",
		Color:            "#FFD600",
		Root:             rootA,
		DefaultHarness:   clients.HarnessClaude,
		DefaultBaseImage: "acf-session:local",
		Allowlist:        clients.DefaultAllowlist(clients.HarnessClaude),
		LoginVolumes:     map[clients.Harness]string{clients.HarnessClaude: "vol_acme_claude"},
		Projects:         []clients.Project{{Name: "api", Path: "api", Kind: clients.ProjectGit}},
	}
	if rec := doAPIReq(t, h, "POST", "/api/clients", tok, profile); rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/clients valid = %d body=%s; want 201", rec.Code, rec.Body.String())
	}
	// Duplicate create -> 409.
	if rec := doAPIReq(t, h, "POST", "/api/clients", tok, profile); rec.Code != http.StatusConflict {
		t.Fatalf("POST /api/clients duplicate = %d; want 409", rec.Code)
	}

	// Update client -> 200; unknown client -> 404.
	profile.Name = "Acme Updated"
	if rec := doAPIReq(t, h, "PUT", "/api/clients/acme", tok, profile); rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/clients/acme = %d body=%s; want 200", rec.Code, rec.Body.String())
	}
	if rec := doAPIReq(t, h, "GET", "/api/clients/missing", tok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/clients/missing = %d; want 404", rec.Code)
	}

	// Start login session and list + stop it.
	if rec := doAPIReq(t, h, "POST", "/api/clients/acme/login", tok, map[string]any{"harness": "claude"}); rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/clients/acme/login = %d body=%s; want 201", rec.Code, rec.Body.String())
	}
	rec = doAPIReq(t, h, "GET", "/api/sessions", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions = %d", rec.Code)
	}
	var sessResp struct {
		Sessions []struct {
			ID         string `json:"id"`
			ClientName string `json:"client_name"`
			State      string `json:"state"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sessResp); err != nil {
		t.Fatal(err)
	}
	if len(sessResp.Sessions) != 1 || sessResp.Sessions[0].ClientName != "Acme Updated" || sessResp.Sessions[0].State != "running" {
		t.Fatalf("unexpected sessions response: %+v", sessResp)
	}
	if rec := doAPIReq(t, h, "POST", "/api/sessions/"+sessResp.Sessions[0].ID+"/stop", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("POST stop session = %d body=%s; want 200", rec.Code, rec.Body.String())
	}

	// Broker pending & missing approve/deny -> 404.
	if rec := doAPIReq(t, h, "GET", "/api/broker/pending", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/broker/pending = %d; want 200", rec.Code)
	}
	if rec := doAPIReq(t, h, "POST", "/api/broker/pending/missing/approve", tok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("POST approve missing = %d; want 404", rec.Code)
	}
	if rec := doAPIReq(t, h, "POST", "/api/broker/pending/missing/deny", tok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("POST deny missing = %d; want 404", rec.Code)
	}

	// Blocked egress hosts.
	if rec := doAPIReq(t, h, "GET", "/api/egress/blocked", tok, nil); rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("evil.example:443")) {
		t.Fatalf("GET /api/egress/blocked = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWorktreeEndpointValidation(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(tmp, "data")
	homeDir := filepath.Join(tmp, "home")
	root := filepath.Join(tmp, "clients", "acme")
	repo := filepath.Join(root, "api")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"commit", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}

	store, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: homeDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(clients.Profile{
		ID:             "acme",
		Name:           "Acme",
		Root:           root,
		DefaultHarness: clients.HarnessClaude,
		Allowlist:      clients.DefaultAllowlist(clients.HarnessClaude),
		LoginVolumes:   map[clients.Harness]string{clients.HarnessClaude: "vol_acme"},
		Projects:       []clients.Project{{Name: "api", Path: "api", Kind: clients.ProjectGit}},
	}); err != nil {
		t.Fatal(err)
	}

	h := newFactoryHandlerWithDeps("127.0.0.1:7337", tok, FactoryDeps{ClientStore: store})
	if rec := doAPIReq(t, h, "POST", "/api/clients/acme/worktrees", tok, map[string]string{
		"repo_path": "api",
		"ticket_id": "T-18",
		"branch":    "feat/t-18",
	}); rec.Code != http.StatusCreated {
		t.Fatalf("POST worktree = %d body=%s; want 201", rec.Code, rec.Body.String())
	}
}
