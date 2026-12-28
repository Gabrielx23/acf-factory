package acf

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

func TestSkillsPipelineReviewMetricsAndInbox(t *testing.T) {
	ctx := context.Background()
	canon := func() string {
		d, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	dataDir := canon()
	homeDir := canon()
	root := canon()
	repo := filepath.Join(root, "repo")
	_ = os.MkdirAll(filepath.Join(repo, "acf-project", "kb", "decisions"), 0o755)
	_ = os.MkdirAll(filepath.Join(repo, "acf-project", "kb", "raw"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "acf-project", "kb", "decisions", "ADR-001-prop.md"),
		[]byte("---\nid: ADR-001\ntype: decision\nstatus: Proposed\n---\n# Proposed ADR\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "acf-project", "kb", "raw", "notes.md"), []byte("raw"), 0o644)

	cStore, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: homeDir})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := cStore.Create(clients.Profile{
		ID: "acme", Name: "Acme", Root: root,
		Projects:       []clients.Project{{Path: "repo", Kind: clients.ProjectGit}},
		DefaultHarness: clients.HarnessClaude,
		LoginVolumes:   map[clients.Harness]string{clients.HarnessClaude: "login-acme-claude"},
		Allowlist:      []string{"api.anthropic.com:443"},
	})
	if err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{res: sessions.ExecResult{
		ExitCode: 0,
		Stdout:   "[acf-local] 1/4 Checking knowledge base links...\nKB check passed\n[acf-local] 2/4 No local checks configured\n[acf-local] Local pipeline passed.",
	}}
	svc, err := NewService(Options{DataDir: dataDir, Clients: cStore, Runner: fr})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Disallowed skill refused.
	if _, err := svc.RunSkill(ctx, SkillRunRequest{ClientID: "acme", ClientRoot: root, RepoPath: "repo", Skill: "rm-rf"}); !errors.Is(err, ErrDisallowedSkill) {
		t.Fatalf("expected ErrDisallowedSkill, got %v", err)
	}
	sk, err := svc.RunSkill(ctx, SkillRunRequest{ClientID: "acme", ClientRoot: root, RepoPath: "repo", Skill: "grill-me", TargetPath: "acf-project/kb/decisions/ADR-001-prop.md", Screen: "decisions"})
	if err != nil || sk.Status != "running" {
		t.Fatalf("RunSkill: %+v %v", sk, err)
	}

	// Blind review refused without green pipeline.
	if _, err := svc.StartBlindReview(ctx, StartReviewRequest{ClientID: "acme", ClientRoot: root, RepoPath: "repo", RefID: "abc123", TicketID: "T-35"}); !errors.Is(err, ErrPipelineRequired) {
		t.Fatalf("expected ErrPipelineRequired, got %v", err)
	}

	// Run local pipeline (flags missing local-checks.sh).
	pip, err := svc.RunLocalPipeline(ctx, PipelineRunRequest{ClientID: "acme", ClientRoot: root, RepoPath: "repo", RefID: "abc123", SessionID: "s1"})
	if err != nil || pip.Status != "passed" || !pip.LocalChecksMissing || len(pip.Steps) != 2 {
		t.Fatalf("unexpected pipeline run: %+v %v", pip, err)
	}

	// Verify chooseReviewHarness marks same-family when only one harness is present.
	if h, mode := chooseReviewHarness(clients.HarnessClaude, map[clients.Harness]string{clients.HarnessClaude: "login-acme-claude"}); h != clients.HarnessClaude || mode != "same-family" {
		t.Fatalf("expected same-family fallback, got %s %s", h, mode)
	}

	// Blind review runs read-only and selects opposite harness when both login volumes exist.
	rev, err := svc.StartBlindReview(ctx, StartReviewRequest{
		ClientID: "acme", ClientRoot: root, RepoPath: "repo", RefID: "abc123", TicketID: "T-35", BuilderHarness: clients.HarnessClaude,
	})
	if err != nil || rev.FamilyMode != "cross-family" || rev.ReviewHarness != "agy" {
		t.Fatalf("unexpected blind review: %+v %v", rev, err)
	}
	if lastStart := fr.starts[len(fr.starts)-1]; !lastStart.ReadOnly {
		t.Fatal("blind review session must be ReadOnly")
	}

	rev, err = svc.RecordReviewOutcome(ctx, rev.ID, VerdictRequestChanges, "Fix edge case")
	if err != nil || rev.Verdict != VerdictRequestChanges {
		t.Fatalf("RecordReviewOutcome: %+v %v", rev, err)
	}
	rev, err = svc.MarkFindingsSentToBuilder(ctx, rev.ID)
	if err != nil || rev.SentToBuilderAt == "" {
		t.Fatalf("MarkFindingsSentToBuilder: %+v %v", rev, err)
	}

	// CheckCommitGate sees green pipeline + non-approved review.
	gate, err := svc.CheckCommitGate(ctx, "acme", repo, "abc123", true)
	if err != nil || !gate.PipelinePassed || gate.ReviewApproved || gate.ReviewFamilyMode != "cross-family" {
		t.Fatalf("unexpected gate status: %+v %v", gate, err)
	}

	// Local metrics leave unreported tokens/cost empty.
	if _, err := svc.RecordLocalMetrics(ctx, LocalMetricsRequest{SessionID: "s1", JobType: "build-from-spec", Rework: 1, Approved: true}); err != nil {
		t.Fatalf("RecordLocalMetrics: %v", err)
	}
	lastExec := strings.Join(fr.execs[len(fr.execs)-1], "|")
	if !strings.Contains(lastExec, "--tokens||") || !strings.Contains(lastExec, "--cost||") {
		t.Fatalf("expected empty tokens/cost passed, got %q", lastExec)
	}

	// Inbox aggregates ADR, raw file, review finding, git write, and blocked host.
	inbox := svc.BuildInbox(ctx, []clients.Record{{Profile: rec}}, []gitbroker.WriteRequest{{ID: "w1", ClientID: "acme", Command: "git push"}}, []egress.BlockedEvent{{ClientID: "acme", Target: "evil.com:443", Reason: "denied"}})
	if len(inbox) != 5 {
		t.Fatalf("expected 5 inbox items, got %d (%+v)", len(inbox), inbox)
	}
}

type fakeLoginRunner struct {
	fakeRunner
	authed map[clients.Harness]bool
}

func (f *fakeLoginRunner) CheckLoginStatus(_ context.Context, clientID string, harness clients.Harness) (sessions.LoginStatus, error) {
	if f.authed[harness] {
		return sessions.LoginStatus{ClientID: clientID, Harness: harness, HasToken: true, State: sessions.LoginStateAuthenticated}, nil
	}
	return sessions.LoginStatus{ClientID: clientID, Harness: harness, State: sessions.LoginStateLogInAgain}, nil
}

func TestRound2Fixes_ContainerGitCheckAndLoginProbeSameFamily(t *testing.T) {
	ctx := context.Background()
	canon := func() string {
		d, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	dataDir, homeDir, root := canon(), canon(), canon()
	repo := filepath.Join(root, "gitapp")
	_ = os.MkdirAll(filepath.Join(repo, ".git"), 0o755)
	cStore, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: homeDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cStore.Create(clients.Profile{
		ID: "acme", Name: "Acme", Root: root,
		Projects:       []clients.Project{{Path: "gitapp", Kind: clients.ProjectGit}},
		DefaultHarness: clients.HarnessClaude,
		Allowlist:      []string{"api.anthropic.com:443"},
	}); err != nil {
		t.Fatal(err)
	}
	flr := &fakeLoginRunner{
		fakeRunner: fakeRunner{res: sessions.ExecResult{ExitCode: 0, Stdout: "[acf-local] Local pipeline passed."}},
		authed:     map[clients.Harness]bool{clients.HarnessClaude: true, clients.HarnessAgy: false},
	}
	svc, err := NewService(Options{DataDir: dataDir, Clients: cStore, Runner: flr})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Reject < 7 char hex prefix for git repos.
	if _, err := svc.RunLocalPipeline(ctx, PipelineRunRequest{ClientID: "acme", ClientRoot: root, RepoPath: "gitapp", RefID: "abc", SessionID: "s1"}); err == nil {
		t.Fatal("expected short git ref rejected")
	}
	// Valid 7+ char SHA passes containerDir, refID, and isGit=1 positionally into ExecInSession (no host git).
	if _, err := svc.RunLocalPipeline(ctx, PipelineRunRequest{ClientID: "acme", ClientRoot: root, RepoPath: "gitapp", RefID: "deadbeef", SessionID: "s1"}); err != nil {
		t.Fatalf("RunLocalPipeline: %v", err)
	}
	lastCmd := flr.execs[len(flr.execs)-1]
	if len(lastCmd) != 7 || lastCmd[0] != "sh" || lastCmd[1] != "-c" || lastCmd[3] != "_" || lastCmd[4] != "/work/gitapp" || lastCmd[5] != "deadbeef" || lastCmd[6] != "1" {
		t.Fatalf("expected positional container git verification args, got %+v", lastCmd)
	}

	// StartBlindReview probes LoginChecker and falls back to same-family when only claude is authenticated.
	rev, err := svc.StartBlindReview(ctx, StartReviewRequest{
		ClientID: "acme", ClientRoot: root, RepoPath: "gitapp", RefID: "deadbeef", TicketID: "T-35", BuilderHarness: clients.HarnessClaude,
	})
	if err != nil {
		t.Fatalf("StartBlindReview: %v", err)
	}
	if rev.ReviewHarness != "claude" || rev.FamilyMode != "same-family" {
		t.Fatalf("expected same-family fallback via LoginChecker, got harness=%s mode=%s", rev.ReviewHarness, rev.FamilyMode)
	}
}
