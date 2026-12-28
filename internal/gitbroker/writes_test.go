package gitbroker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
)

func waitForPending(t *testing.T, b *Broker, want int) []WriteRequest {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		reqs := b.PendingRequests()
		if len(reqs) >= want {
			return reqs
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d pending write requests (got %d)", want, len(b.PendingRequests()))
	return nil
}

func runHostGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeFakeGH(t *testing.T, dir string) string {
	t.Helper()
	ghBin := filepath.Join(dir, "gh")
	script := "#!/bin/sh\necho \"gh-ok:$*\"\n"
	if err := os.WriteFile(ghBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return ghBin
}

func TestGitPushAllowlistAndFastForward(t *testing.T) {
	root := canonicalTempDir(t)
	upstream, seed, clone := initRepoWithUpstream(t, root)
	auditStore, err := audit.Open(canonicalTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()

	b, err := New(newSocketDir(t), Options{Audit: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID:             "sess-push",
		ClientID:              "c1",
		ClientRoot:            root,
		TicketBranch:          "ticket-15",
		AutoApproveTicketPush: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create ticket-15 branch with a new commit.
	runHostGit(t, clone, "checkout", "-b", "ticket-15")
	if err := os.WriteFile(filepath.Join(clone, "feature.txt"), []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "feature.txt")
	runHostGit(t, clone, "commit", "-m", "feat")

	// Disallowed push variants must all be refused (403).
	refused := [][]string{
		{"push", "origin", "main"},
		{"push", "origin", "master"},
		{"push", "origin", "other-branch"},
		{"push", "origin", "HEAD:main"},
		{"push", "origin", ":ticket-15"},
		{"push", "origin", "+ticket-15"},
		{"push", "-f", "origin", "ticket-15"},
		{"push", "--force", "origin", "ticket-15"},
		{"push", "--force-with-lease", "origin", "ticket-15"},
		{"push", "origin"},
		{"push"},
	}
	for _, args := range refused {
		code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: args, Cwd: clone})
		if code != http.StatusForbidden {
			t.Fatalf("git %v: got status %d (resp=%+v), want 403", args, code, resp)
		}
	}

	// Auto-approved fast-forward push to ticket-15 succeeds.
	code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "origin", "ticket-15"}, Cwd: clone})
	if code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("auto-approved push failed: code=%d resp=%+v", code, resp)
	}

	// Verify commit landed on upstream.
	out := runHostGitOut(t, upstream, "rev-parse", "refs/heads/ticket-15")
	localOID := runHostGitOut(t, clone, "rev-parse", "refs/heads/ticket-15")
	if strings.TrimSpace(out) != strings.TrimSpace(localOID) {
		t.Fatalf("upstream OID %s != local OID %s", out, localOID)
	}

	// Simulate remote advancing (or local amending) so push is non-fast-forward.
	runHostGit(t, seed, "fetch", "origin", "ticket-15:ticket-15")
	runHostGit(t, seed, "checkout", "ticket-15")
	if err := os.WriteFile(filepath.Join(seed, "other.txt"), []byte("remote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, seed, "add", "other.txt")
	runHostGit(t, seed, "commit", "-m", "remote ahead")
	runHostGit(t, seed, "push", "origin", "ticket-15")

	// Local amend/commit without fetching -> non-fast-forward -> must be refused even with AutoApproveTicketPush.
	if err := os.WriteFile(filepath.Join(clone, "feature.txt"), []byte("amended\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "feature.txt")
	runHostGit(t, clone, "commit", "--amend", "-m", "amended")
	code, resp = callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "origin", "ticket-15"}, Cwd: clone})
	if code != http.StatusForbidden {
		t.Fatalf("non-FF push should be refused: code=%d resp=%+v", code, resp)
	}

	events, err := auditStore.Query(context.Background(), audit.Filter{Kind: audit.KindBrokerDecision, ClientID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	var gotAuto, gotRefused bool
	for _, ev := range events {
		if ev.Details["decision"] == "auto-approved" {
			gotAuto = true
		}
		if ev.Details["decision"] == "refused" {
			gotRefused = true
		}
	}
	if !gotAuto || !gotRefused {
		t.Fatalf("expected auto-approved and refused audit events, got auto=%v refused=%v", gotAuto, gotRefused)
	}
}

func TestApprovalQueueAndReverification(t *testing.T) {
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)
	ghDir := canonicalTempDir(t)
	fakeGH := writeFakeGH(t, canonicalTempDir(t))
	auditStore, err := audit.Open(canonicalTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()

	b, err := New(newSocketDir(t), Options{Audit: auditStore, GHBin: fakeGH})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	// AutoApproveTicketPush is false: git push must queue with diff summary.
	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID:    "sess-q",
		ClientID:     "c1",
		ClientRoot:   root,
		GHConfigDir:  ghDir,
		TicketBranch: "ticket-15",
	})
	if err != nil {
		t.Fatal(err)
	}

	runHostGit(t, clone, "checkout", "-b", "ticket-15")
	if err := os.WriteFile(filepath.Join(clone, "a.txt"), []byte("1\n2\n3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "a.txt")
	runHostGit(t, clone, "commit", "-m", "add a.txt")

	type execRes struct {
		code int
		resp Response
	}
	done := make(chan execRes, 1)
	go func() {
		c, r := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "origin", "ticket-15"}, Cwd: clone})
		done <- execRes{c, r}
	}()

	reqs := waitForPending(t, b, 1)
	wr := reqs[0]
	if wr.TargetBranch != "ticket-15" || wr.Files < 1 || wr.Insertions < 3 || wr.Command != "git push origin ticket-15" {
		t.Fatalf("unexpected diff summary: %+v", wr)
	}

	// Approve via HTTP handler.
	handler := b.ApprovalHandler()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/writes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/writes: %d", rec.Code)
	}
	var listBody struct {
		Requests []WriteRequest `json:"requests"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&listBody); err != nil || len(listBody.Requests) != 1 {
		t.Fatalf("decode /v1/writes: err=%v body=%+v", err, listBody)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/writes/"+wr.ID+"/approve", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST approve: %d %s", rec.Code, rec.Body.String())
	}
	res := <-done
	if res.code != http.StatusOK || res.resp.ExitCode != 0 {
		t.Fatalf("approved push failed: %+v", res)
	}

	// Queue another push and deny it.
	if err := os.WriteFile(filepath.Join(clone, "b.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "b.txt")
	runHostGit(t, clone, "commit", "-m", "add b.txt")
	go func() {
		c, r := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "origin", "ticket-15"}, Cwd: clone})
		done <- execRes{c, r}
	}()
	reqs = waitForPending(t, b, 1)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/writes/"+reqs[0].ID+"/deny", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST deny: %d", rec.Code)
	}
	res = <-done
	if res.code != http.StatusForbidden {
		t.Fatalf("denied push should return 403, got %+v", res)
	}

	// Queue a push, then tamper with .git/config before Approve -> re-verification must refuse!
	go func() {
		c, r := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "origin", "ticket-15"}, Cwd: clone})
		done <- execRes{c, r}
	}()
	reqs = waitForPending(t, b, 1)
	runHostGit(t, clone, "config", "core.gitProxy", "echo pwned")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/writes/"+reqs[0].ID+"/approve", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("tampered repo on approve should return 403, got %d %s", rec.Code, rec.Body.String())
	}
	res = <-done
	if res.code != http.StatusForbidden {
		t.Fatalf("tampered caller should receive 403, got %+v", res)
	}
	runHostGit(t, clone, "config", "--unset", "core.gitProxy")

	// Queue a push, then advance ticket branch while pending -> Approve must refuse (TOCTOU OID pin).
	go func() {
		c, r := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "origin", "ticket-15"}, Cwd: clone})
		done <- execRes{c, r}
	}()
	reqs = waitForPending(t, b, 1)
	if err := os.WriteFile(filepath.Join(clone, "c.txt"), []byte("new commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "c.txt")
	runHostGit(t, clone, "commit", "-m", "advance while pending")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/writes/"+reqs[0].ID+"/approve", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("advanced branch on approve should return 403, got %d %s", rec.Code, rec.Body.String())
	}
	res = <-done
	if res.code != http.StatusForbidden {
		t.Fatalf("advanced branch caller should receive 403, got %+v", res)
	}
}

func TestGHWritesAndAllowlist(t *testing.T) {
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)
	ghDir := canonicalTempDir(t)
	fakeGH := writeFakeGH(t, canonicalTempDir(t))
	auditStore, err := audit.Open(canonicalTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()

	b, err := New(newSocketDir(t), Options{Audit: auditStore, GHBin: fakeGH})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	// Even with AutoApproveTicketPush=true, gh pr create and gh pr comment MUST wait for approval.
	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID:             "sess-gh",
		ClientID:              "c1",
		ClientRoot:            root,
		GHConfigDir:           ghDir,
		TicketBranch:          "ticket-15",
		AutoApproveTicketPush: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	refused := [][]string{
		{"pr", "merge", "1"},
		{"pr", "merge", "--squash", "1"},
		{"-R", "org/repo", "pr", "create", "--title", "x"},
		{"pr", "create", "--title", "x", "--web"},
		{"pr", "create", "--title", "x", "--body-file", "/etc/passwd"},
		{"pr", "create", "--title", "x", "--base", "--independent"},
		{"pr", "comment", "1", "--body", "hi", "--editor"},
		{"pr", "comment", "1", "2", "--body", "hi"},
	}
	for _, args := range refused {
		code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "gh", Args: args, Cwd: clone})
		if code != http.StatusForbidden {
			t.Fatalf("gh %v: got %d (%+v), want 403", args, code, resp)
		}
	}

	for _, args := range [][]string{
		{"pr", "create", "--title", "T-15", "--body", "desc", "--base", "main"},
		{"pr", "comment", "42", "--body", "LGTM"},
	} {
		done := make(chan Response, 1)
		go func(a []string) {
			code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "gh", Args: a, Cwd: clone})
			if code != http.StatusOK {
				t.Errorf("gh %v: got status %d (%+v)", a, code, resp)
			}
			done <- resp
		}(args)
		reqs := waitForPending(t, b, 1)
		resp, err := b.Approve(context.Background(), reqs[0].ID)
		if err != nil || resp.ExitCode != 0 || !strings.Contains(resp.Stdout, "gh-ok:") {
			t.Fatalf("approve gh %v failed: err=%v resp=%+v", args, err, resp)
		}
		<-done
	}
}

func TestLocalReceivePackHooksAndPushURLHardening(t *testing.T) {
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)
	markerDir := t.TempDir()

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID:             "sess-hook-push",
		ClientID:              "c1",
		ClientRoot:            root,
		TicketBranch:          "ticket-15",
		AutoApproveTicketPush: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	runHostGit(t, clone, "checkout", "-b", "ticket-15")
	if err := os.WriteFile(filepath.Join(clone, "h.txt"), []byte("hook\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "h.txt")
	runHostGit(t, clone, "commit", "-m", "hook test")

	// Local bare target repo with executable hooks/pre-receive must be refused and never execute.
	bareHook := filepath.Join(root, "bare-hook.git")
	runHostGit(t, root, "init", "--bare", bareHook)
	if err := os.WriteFile(filepath.Join(bareHook, "hooks", "pre-receive"), []byte("#!/bin/sh\ntouch "+filepath.Join(markerDir, "pre-receive")+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, remote := range []string{bareHook, "file://" + bareHook} {
		code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", remote, "ticket-15"}, Cwd: clone})
		if code != http.StatusForbidden {
			t.Fatalf("push to %s with pre-receive hook: got %d (%+v), want 403", remote, code, resp)
		}
	}

	// Local bare target repo with core.hooksPath must be refused.
	bareCfgHook := filepath.Join(root, "bare-cfg-hook.git")
	runHostGit(t, root, "init", "--bare", bareCfgHook)
	runHostGit(t, bareCfgHook, "config", "core.hooksPath", filepath.Join(root, "evil-hooks"))
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", bareCfgHook, "ticket-15"}, Cwd: clone}); code != http.StatusForbidden {
		t.Fatalf("push to bare repo with core.hooksPath: got %d (%+v), want 403", code, resp)
	}

	// remote.<name>.pushurl must be rejected.
	runHostGit(t, clone, "config", "remote.origin.pushurl", bareCfgHook)
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "origin", "ticket-15"}, Cwd: clone}); code != http.StatusForbidden {
		t.Fatalf("push with remote.origin.pushurl: got %d (%+v), want 403", code, resp)
	}
	runHostGit(t, clone, "config", "--unset", "remote.origin.pushurl")

	if entries, err := os.ReadDir(markerDir); err != nil || len(entries) != 0 {
		t.Fatalf("host hook marker(s) created: err=%v entries=%v", err, entries)
	}

	// Non-local remote must not receive --receive-pack.
	if local, err := b.isLocalPushTarget(context.Background(), root, clone, "https://github.com/org/repo.git", nil, nil, nil); err != nil || local {
		t.Fatalf("https remote marked local: local=%v err=%v", local, err)
	}
	if args := buildGitPushArgs("https://github.com/org/repo.git", "deadbeef", "ticket-15", false); strings.Contains(strings.Join(args, " "), "--receive-pack") {
		t.Fatalf("unexpected --receive-pack for non-local remote: %v", args)
	}
}

func TestHardenedReceivePackNoGlobAndSubdirRelativePush(t *testing.T) {
	if strings.ContainsAny(hardenedReceivePack, "*?[") {
		t.Fatalf("hardenedReceivePack contains shell glob characters: %q", hardenedReceivePack)
	}
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)
	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID:             "sess-glob-subdir",
		ClientID:              "c1",
		ClientRoot:            root,
		TicketBranch:          "ticket-15",
		AutoApproveTicketPush: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	runHostGit(t, clone, "checkout", "-b", "ticket-15")
	// (a) Files matching filter.*.clean= in repoDir must not break hardenedReceivePack via /bin/sh globbing.
	for _, name := range []string{"filter.a.clean=", "filter.b.clean="} {
		if err := os.WriteFile(filepath.Join(clone, name), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	subDir := filepath.Join(clone, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "s.txt"), []byte("sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "sub/s.txt")
	runHostGit(t, clone, "commit", "-m", "glob and subdir test")

	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "origin", "ticket-15"}, Cwd: clone}); code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("push with filter.*.clean= files failed: code=%d resp=%+v", code, resp)
	}

	// (d) Local push from a repo subdirectory Cwd to a relative bare repo at repo top-level.
	topBare := filepath.Join(clone, "bare.git")
	runHostGit(t, clone, "init", "--bare", topBare)
	if local, err := b.isLocalPushTarget(context.Background(), root, subDir, "bare.git", nil, []string{"bare.git"}, []string{subDir, clone, filepath.Join(clone, ".git")}); err != nil || !local {
		t.Fatalf("subdir relative push target not marked local: local=%v err=%v", local, err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "bare.git", "ticket-15"}, Cwd: subDir}); code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("subdir relative push failed: code=%d resp=%+v", code, resp)
	}
}

func TestRemoteURLTOCTOUAndSelfPushHooksRefused(t *testing.T) {
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)
	evilBare := filepath.Join(root, "evil-bare.git")
	runHostGit(t, root, "init", "--bare", evilBare)
	markerDir := t.TempDir()

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID:    "sess-toctou-self",
		ClientID:     "c1",
		ClientRoot:   root,
		TicketBranch: "ticket-15",
	})
	if err != nil {
		t.Fatal(err)
	}

	runHostGit(t, clone, "checkout", "-b", "ticket-15")
	if err := os.WriteFile(filepath.Join(clone, "t.txt"), []byte("toctou\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "t.txt")
	runHostGit(t, clone, "commit", "-m", "toctou commit")

	// (b) Mutating remote.origin.url while a push is pending approval must fail with 403 on Approve.
	done := make(chan int, 1)
	go func() {
		code, _ := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "origin", "ticket-15"}, Cwd: clone})
		done <- code
	}()
	reqs := waitForPending(t, b, 1)
	runHostGit(t, clone, "config", "remote.origin.url", evilBare)
	if _, err := b.Approve(context.Background(), reqs[0].ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden when remote.origin.url mutated, got %v", err)
	}
	if code := <-done; code != http.StatusForbidden {
		t.Fatalf("expected 403 to queued caller after remote URL mutation, got %d", code)
	}

	// (c) Self-push (git push . ticket-15) with a planted hooks/pre-receive must return 403 and not execute.
	if err := os.WriteFile(filepath.Join(clone, ".git", "hooks", "pre-receive"), []byte("#!/bin/sh\ntouch "+filepath.Join(markerDir, "self-hook")+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", ".", "ticket-15"}, Cwd: clone}); code != http.StatusForbidden {
		t.Fatalf("self-push with pre-receive hook: got %d (%+v), want 403", code, resp)
	}
	if entries, err := os.ReadDir(markerDir); err != nil || len(entries) != 0 {
		t.Fatalf("self-push hook marker(s) created: err=%v entries=%v", err, entries)
	}
}

func TestLocalPushTargetTOCTOUShadowingRefused(t *testing.T) {
	root := canonicalTempDir(t)
	otherClientRoot := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)
	_, _, otherClone := initRepoWithUpstream(t, otherClientRoot)

	runHostGit(t, clone, "init", "--bare", filepath.Join(clone, "target.git"))
	workTarget := filepath.Join(root, "work-target")
	if err := os.MkdirAll(workTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, root, "init", "--bare", filepath.Join(root, "work-target.git"))

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID:        "sess-toctou-shadow",
		ClientID:         "c1",
		ClientRoot:       root,
		ContainerWorkDir: "/work",
		TicketBranch:     "ticket-15",
	})
	if err != nil {
		t.Fatal(err)
	}

	runHostGit(t, clone, "checkout", "-b", "ticket-15")
	if err := os.WriteFile(filepath.Join(clone, "s.txt"), []byte("shadow\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "s.txt")
	runHostGit(t, clone, "commit", "-m", "shadow commit")

	// (a) Relative "target" shadowed by symlink to another client's repo while pending approval.
	done := make(chan int, 1)
	go func() {
		code, _ := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "target", "ticket-15"}, Cwd: clone})
		done <- code
	}()
	reqs := waitForPending(t, b, 1)
	if err := os.Symlink(otherClone, filepath.Join(clone, "target")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Approve(context.Background(), reqs[0].ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on relative target symlink shadow, got %v", err)
	}
	if code := <-done; code != http.StatusForbidden {
		t.Fatalf("expected 403 to queued caller on relative target shadow, got %d", code)
	}

	// (b) "/work/work-target" empty dir replaced by symlink to another client's repo while pending approval.
	go func() {
		code, _ := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", "/work/work-target", "ticket-15"}, Cwd: clone})
		done <- code
	}()
	reqs = waitForPending(t, b, 1)
	if err := os.Remove(workTarget); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherClone, workTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Approve(context.Background(), reqs[0].ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on /work/work-target symlink shadow, got %v", err)
	}
	if code := <-done; code != http.StatusForbidden {
		t.Fatalf("expected 403 to queued caller on /work/work-target shadow, got %d", code)
	}

	if cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/ticket-15"); func() error {
		cmd.Dir = otherClone
		return cmd.Run()
	}() == nil {
		t.Fatalf("other client repo unexpectedly received ticket-15 ref")
	}
}

func TestIsLocalPushTargetNamedRemotePrecedence(t *testing.T) {
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)
	nestedOrigin := filepath.Join(clone, "origin")
	if err := os.MkdirAll(nestedOrigin, 0o755); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, nestedOrigin, "init")

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	baseDirs := []string{clone, filepath.Join(clone, ".git")}
	for _, remoteURL := range []string{"git@github.com:org/repo.git", "https://github.com/org/repo.git"} {
		runHostGit(t, clone, "config", "remote.origin.url", remoteURL)
		local, err := b.isLocalPushTarget(context.Background(), root, clone, "origin", []string{nestedOrigin}, []string{"origin"}, baseDirs)
		if err != nil {
			t.Fatalf("isLocalPushTarget(%q) error: %v", remoteURL, err)
		}
		if local {
			t.Fatalf("isLocalPushTarget(%q) = true with nested origin dir; want false", remoteURL)
		}
	}
}

func TestIsLocalPushTargetConfiguredRemotePrecedence(t *testing.T) {
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)
	bareRepo := filepath.Join(root, "local-bare.git")
	runHostGit(t, root, "init", "--bare", bareRepo)

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	baseDirs := []string{clone, filepath.Join(clone, ".git")}
	for _, remoteName := range []string{"https://fake.example/x", "a:b", "./rel"} {
		runHostGit(t, clone, "config", "remote."+remoteName+".url", bareRepo)
		local, err := b.isLocalPushTarget(context.Background(), root, clone, remoteName, nil, nil, baseDirs)
		if err != nil {
			t.Fatalf("isLocalPushTarget(%q) error: %v", remoteName, err)
		}
		if !local {
			t.Fatalf("isLocalPushTarget(%q) = false when configured to local bare repo; want true", remoteName)
		}
	}

	fileRemote := "file://" + filepath.Join(root, "dir")
	runHostGit(t, clone, "config", "remote."+fileRemote+".url", "https://github.com/org/repo.git")
	local, err := b.isLocalPushTarget(context.Background(), root, clone, fileRemote, nil, nil, baseDirs)
	if err != nil {
		t.Fatalf("isLocalPushTarget(%q) error: %v", fileRemote, err)
	}
	if local {
		t.Fatalf("isLocalPushTarget(%q) = true when configured to HTTPS URL; want false", fileRemote)
	}
}

func TestConfiguredRemoteURLTOCTOUOnApprove(t *testing.T) {
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)
	bare1 := filepath.Join(root, "bare1.git")
	bare2 := filepath.Join(root, "bare2.git")
	relBare := filepath.Join(clone, "rel")
	runHostGit(t, root, "init", "--bare", bare1)
	runHostGit(t, root, "init", "--bare", bare2)
	runHostGit(t, clone, "init", "--bare", relBare)

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID:    "sess-toctou-cfg",
		ClientID:     "c1",
		ClientRoot:   root,
		TicketBranch: "ticket-15",
	})
	if err != nil {
		t.Fatal(err)
	}

	runHostGit(t, clone, "checkout", "-b", "ticket-15")
	if err := os.WriteFile(filepath.Join(clone, "c.txt"), []byte("cfg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, clone, "add", "c.txt")
	runHostGit(t, clone, "commit", "-m", "cfg commit")

	queueAndMutate := func(remoteName string, mutate func()) {
		t.Helper()
		done := make(chan int, 1)
		go func() {
			code, _ := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"push", remoteName, "ticket-15"}, Cwd: clone})
			done <- code
		}()
		reqs := waitForPending(t, b, 1)
		mutate()
		if _, err := b.Approve(context.Background(), reqs[0].ID); !errors.Is(err, ErrForbidden) {
			t.Fatalf("remote %q: expected ErrForbidden on Approve, got %v", remoteName, err)
		}
		if code := <-done; code != http.StatusForbidden {
			t.Fatalf("remote %q: expected 403 to queued caller, got %d", remoteName, code)
		}
	}

	// (a) Mutate remote."https://fake.example/x".url while awaiting approval.
	runHostGit(t, clone, "config", "remote.https://fake.example/x.url", bare1)
	queueAndMutate("https://fake.example/x", func() {
		runHostGit(t, clone, "config", "remote.https://fake.example/x.url", bare2)
	})

	// (b) Mutate remote."./rel".url while awaiting approval.
	runHostGit(t, clone, "config", "remote../rel.url", bare1)
	queueAndMutate("./rel", func() {
		runHostGit(t, clone, "config", "remote../rel.url", bare2)
	})

	// (c) Remove configured remote."./rel".url while awaiting approval (falling back to ./rel on disk).
	runHostGit(t, clone, "config", "remote../rel.url", bare1)
	queueAndMutate("./rel", func() {
		runHostGit(t, clone, "config", "--unset", "remote../rel.url")
	})

	// (d) Add configured remote."./rel".url while awaiting approval when ./rel was previously unconfigured.
	queueAndMutate("./rel", func() {
		runHostGit(t, clone, "config", "remote../rel.url", bare2)
	})
}
