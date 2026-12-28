package gitbroker

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
)

type fakePushGate struct {
	mu      sync.Mutex
	byOID   map[string]PushGateStatus
	preRuns int
}

func (f *fakePushGate) CheckCommitGate(_ context.Context, _, _, commitSHA string, requireBlindReview bool) (PushGateStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.byOID[commitSHA]
	if !st.PipelinePassed && st.Reason == "" {
		st.Reason = "missing green pipeline"
	}
	if requireBlindReview && !st.ReviewApproved && st.ReviewVerdict == "" {
		st.ReviewVerdict = "missing"
	}
	return st, nil
}

func initPushGateRepo(t *testing.T) (root, repo, commit1 string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	upstream := filepath.Join(root, "upstream.git")
	repo = filepath.Join(root, "repo")
	run := func(dir string, args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(root, "init", "--bare", upstream)
	run(root, "init", repo)
	run(repo, "config", "user.email", "t@example.com")
	run(repo, "config", "user.name", "Test")
	run(repo, "remote", "add", "origin", upstream)
	run(repo, "checkout", "-b", "feat/t-36")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("1\n"), 0o644)
	run(repo, "add", "a.txt")
	run(repo, "commit", "-m", "c1")
	commit1 = run(repo, "rev-parse", "HEAD")
	return root, repo, commit1
}

func TestPushGateEnforcementAndTOCTOU(t *testing.T) {
	ctx := context.Background()
	root, repo, c1 := initPushGateRepo(t)
	auditStore, err := audit.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()
	gate := &fakePushGate{byOID: map[string]PushGateStatus{}}
	broker, err := New(t.TempDir(), Options{
		Audit:    auditStore,
		PushGate: gate,
		PrePushPipeline: func(_ context.Context, _ SessionSpec, _ string, sha string) error {
			gate.mu.Lock()
			defer gate.mu.Unlock()
			gate.preRuns++
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()

	// Auto-approve with review required: refused without green pipeline.
	ep1, err := broker.StartSession(ctx, SessionSpec{
		SessionID: "s1", ClientID: "acme", ClientRoot: root, ContainerWorkDir: "/work",
		TicketBranch: "feat/t-36", AutoApproveTicketPush: true, RequireBlindReview: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, resp := callBroker(t, ep1.SocketPath, ep1.Token, Request{Tool: "git", Args: []string{"push", "origin", "feat/t-36"}, Cwd: "/work/repo"})
	if code != http.StatusForbidden || !strings.Contains(resp.Error, "pipeline") {
		t.Fatalf("expected pipeline block, got %d %+v", code, resp)
	}
	if gate.preRuns != 1 {
		t.Fatalf("expected pre-push pipeline triggered once, got %d", gate.preRuns)
	}

	// Green pipeline without review APPROVE: refused when RequireBlindReview is true.
	gate.mu.Lock()
	gate.byOID[c1] = PushGateStatus{PipelinePassed: true, ReviewApproved: false, ReviewVerdict: "REQUEST CHANGES", ReviewFamilyMode: "same-family"}
	gate.mu.Unlock()
	code, resp = callBroker(t, ep1.SocketPath, ep1.Token, Request{Tool: "git", Args: []string{"push", "origin", "feat/t-36"}, Cwd: "/work/repo"})
	if code != http.StatusForbidden || !strings.Contains(resp.Error, "blind review") {
		t.Fatalf("expected review block, got %d %+v", code, resp)
	}

	// Green pipeline + review disabled: auto-approve succeeds.
	ep2, err := broker.StartSession(ctx, SessionSpec{
		SessionID: "s2", ClientID: "acme", ClientRoot: root, ContainerWorkDir: "/work",
		TicketBranch: "feat/t-36", AutoApproveTicketPush: true, RequireBlindReview: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, resp = callBroker(t, ep2.SocketPath, ep2.Token, Request{Tool: "git", Args: []string{"push", "origin", "feat/t-36"}, Cwd: "/work/repo"})
	if code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("expected push allowed with review disabled, got %d %+v", code, resp)
	}

	// Pipeline still required even when RequireBlindReview is false.
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("2\n"), 0o644)
	cmd := exec.Command("git", "commit", "-am", "c2")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit c2: %v %s", err, out)
	}
	code, _ = callBroker(t, ep2.SocketPath, ep2.Token, Request{Tool: "git", Args: []string{"push", "origin", "feat/t-36"}, Cwd: "/work/repo"})
	if code != http.StatusForbidden {
		t.Fatalf("expected new commit blocked without pipeline, got %d", code)
	}

	// Manual approval queue metadata + TOCTOU re-check when approval is revoked before click.
	shaOut, _ := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	c2 := strings.TrimSpace(string(shaOut))
	gate.mu.Lock()
	gate.byOID[c2] = PushGateStatus{PipelinePassed: true, ReviewApproved: true, ReviewVerdict: "APPROVE", ReviewFamilyMode: "same-family"}
	gate.mu.Unlock()
	ep3, err := broker.StartSession(ctx, SessionSpec{
		SessionID: "s3", ClientID: "acme", ClientRoot: root, ContainerWorkDir: "/work",
		TicketBranch: "feat/t-36", AutoApproveTicketPush: false, RequireBlindReview: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		c, _ := callBroker(t, ep3.SocketPath, ep3.Token, Request{Tool: "git", Args: []string{"push", "origin", "feat/t-36"}, Cwd: "/work/repo"})
		done <- c
	}()
	deadline := time.Now().Add(3 * time.Second)
	var pending []WriteRequest
	for time.Now().Before(deadline) {
		pending = broker.PendingRequests()
		if len(pending) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending request, got %d", len(pending))
	}
	if !pending[0].PipelinePassed || pending[0].ReviewVerdict != "APPROVE" || pending[0].ReviewFamilyMode != "same-family" {
		t.Fatalf("missing gate metadata on pending write: %+v", pending[0])
	}
	// Revoke approval before Approve executes.
	gate.mu.Lock()
	gate.byOID[c2] = PushGateStatus{PipelinePassed: true, ReviewApproved: false, ReviewVerdict: "REQUEST CHANGES"}
	gate.mu.Unlock()
	if _, err := broker.Approve(ctx, pending[0].ID); err == nil {
		t.Fatal("expected TOCTOU Approve refused after review revoked")
	}
	if got := <-done; got != http.StatusForbidden {
		t.Fatalf("expected 403 returned to session, got %d", got)
	}
}
