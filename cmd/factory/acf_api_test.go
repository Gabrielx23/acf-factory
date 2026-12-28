package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/acf"
	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

func TestACFRoutesFlipConflictInboxAndSnapshots(t *testing.T) {
	canon := func() string {
		d, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	dataDir, homeDir, root := canon(), canon(), canon()
	repo := filepath.Join(root, "app")
	_ = os.MkdirAll(filepath.Join(repo, "acf-project", "kb", "decisions"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "acf-project", "kb", "decisions", "ADR-001-x.md"),
		[]byte("---\nid: ADR-001\ntype: decision\nstatus: Proposed\napprover: pending\n---\n# ADR-001: X\n"), 0o644)

	cStore, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: homeDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cStore.Create(clients.Profile{
		ID: "acme", Name: "Acme", Root: root,
		Projects:       []clients.Project{{Path: "app", Kind: clients.ProjectPlainFolder}},
		DefaultHarness: clients.HarnessClaude,
		Allowlist:      []string{"api.anthropic.com:443"},
	}); err != nil {
		t.Fatal(err)
	}
	auditStore, err := audit.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()
	snapMgr, err := sessions.NewSnapshotManager(dataDir, cStore, auditStore)
	if err != nil {
		t.Fatal(err)
	}
	defer snapMgr.Close()
	acfSvc, err := acf.NewService(acf.Options{DataDir: dataDir, Clients: cStore, Audit: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	defer acfSvc.Close()

	bound := "127.0.0.1:7337"
	tok := "0123456789abcdef0123456789abcdef"
	h := newFactoryHandlerWithDeps(bound, tok, FactoryDeps{
		AuditStore: auditStore, ClientStore: cStore, ACFService: acfSvc, SnapshotManager: snapMgr,
	})
	call := func(method, target string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, "http://"+bound+target, &buf)
		req.Host = bound
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	if rr := call("GET", "/api/acf/status", nil); rr.Code != 200 {
		t.Fatalf("status: %d %s", rr.Code, rr.Body.String())
	}
	rr := call("GET", "/api/acf/clients/acme/repo?repo_path=app", nil)
	if rr.Code != 200 {
		t.Fatalf("repo: %d %s", rr.Code, rr.Body.String())
	}
	var view acf.RepoView
	_ = json.Unmarshal(rr.Body.Bytes(), &view)
	if len(view.Decisions) != 1 {
		t.Fatalf("expected 1 ADR, got %+v", view)
	}
	if rr := call("GET", "/api/inbox", nil); rr.Code != 200 || !bytes.Contains(rr.Body.Bytes(), []byte("Proposed ADR")) {
		t.Fatalf("inbox: %d %s", rr.Code, rr.Body.String())
	}
	// Traversal refused (S-23).
	if rr := call("POST", "/api/acf/clients/acme/flip", map[string]string{
		"repo_path": "app", "note_path": "../../evil.md", "new_status": "Accepted",
	}); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on traversal, got %d %s", rr.Code, rr.Body.String())
	}
	// Valid flip + conflict.
	if rr := call("POST", "/api/acf/clients/acme/flip", map[string]string{
		"repo_path": "app", "note_path": view.Decisions[0].Path, "new_status": "Accepted", "approver": "Gabriel", "expected_hash": view.Decisions[0].SHA256,
	}); rr.Code != http.StatusOK {
		t.Fatalf("expected 200 on flip, got %d %s", rr.Code, rr.Body.String())
	}
	if rr := call("POST", "/api/acf/clients/acme/flip", map[string]string{
		"repo_path": "app", "note_path": view.Decisions[0].Path, "new_status": "Rejected", "expected_hash": view.Decisions[0].SHA256,
	}); rr.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale hash, got %d %s", rr.Code, rr.Body.String())
	}
	// Snapshot capture + list.
	if rr := call("POST", "/api/clients/acme/snapshots", map[string]string{"project_path": "app", "kind": "manual"}); rr.Code != http.StatusCreated {
		t.Fatalf("snapshot capture: %d %s", rr.Code, rr.Body.String())
	}
	if rr := call("GET", "/api/clients/acme/snapshots?project_path=app", nil); rr.Code != http.StatusOK {
		t.Fatalf("snapshot list: %d %s", rr.Code, rr.Body.String())
	}
	// Verify snake_case LocalMetricsRequest JSON tags decode cleanly (does not return 400 unknown field).
	if rr := call("POST", "/api/acf/clients/acme/metrics/record", map[string]any{
		"session_id": "s-missing", "repo_path": "app", "job_type": "build-from-spec", "rework": 1, "approved": true,
	}); rr.Code == http.StatusBadRequest && bytes.Contains(rr.Body.Bytes(), []byte("unknown field")) {
		t.Fatalf("metrics/record failed JSON decode: %d %s", rr.Code, rr.Body.String())
	}
}
