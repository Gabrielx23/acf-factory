package acf

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

type fakeRunner struct {
	starts []sessions.StartRequest
	execs  [][]string
	res    sessions.ExecResult
}

func (f *fakeRunner) Start(_ context.Context, req sessions.StartRequest) (sessions.Session, error) {
	f.starts = append(f.starts, req)
	return sessions.Session{ID: "sess-fake-1", ClientID: req.ClientID, Harness: req.Harness, State: sessions.StateRunning}, nil
}

func (f *fakeRunner) ExecInSession(_ context.Context, _ string, cmd []string) (sessions.ExecResult, error) {
	f.execs = append(f.execs, cmd)
	return f.res, nil
}

func TestPinnedVersionAndContract(t *testing.T) {
	ver := PinnedVersion()
	if ver != "0.2.5" {
		t.Fatalf("expected pinned version 0.2.5, got %q", ver)
	}
	spec, err := EmbeddedContract()
	if err != nil {
		t.Fatalf("EmbeddedContract: %v", err)
	}
	if !spec.IsKnownVersion("0.2.4") || !spec.IsKnownVersion("0.2.5") || spec.IsKnownVersion("9.9.9") {
		t.Fatalf("unexpected contract versions: %+v", spec.Versions)
	}
	if !spec.IsAllowedDecisionFlip("Accepted") || !spec.IsAllowedDecisionFlip("Superseded by [[ADR-002]]") || spec.IsAllowedDecisionFlip("Proposed") {
		t.Fatalf("unexpected decision flip rules: %+v", spec.WritableDecisions)
	}
	if !spec.IsAllowedLanguageFlip("confirmed") || spec.IsAllowedLanguageFlip("unconfirmed") {
		t.Fatalf("unexpected language flip rules: %+v", spec.WritableLanguage)
	}
}

func TestReadRepoExamplesAndFactorySelf(t *testing.T) {
	// 1. ACF billing-service example
	examplesRoot := "/Users/gabriel/Dev/agentic-coding-framework/examples"
	if _, err := os.Stat(examplesRoot); err == nil {
		billing, err := ReadRepo(examplesRoot, "billing-service")
		if err != nil {
			t.Fatalf("read billing-service: %v", err)
		}
		if billing.KBLayout != "kb" || len(billing.Language) != 1 || len(billing.Decisions) != 1 || len(billing.Architecture) != 2 {
			t.Fatalf("unexpected billing-service view: layout=%s lang=%d dec=%d arch=%d unreadable=%+v",
				billing.KBLayout, len(billing.Language), len(billing.Decisions), len(billing.Architecture), billing.UnreadableFiles)
		}
		subs, err := ReadRepo(examplesRoot, "subscription-service")
		if err != nil {
			t.Fatalf("read subscription-service: %v", err)
		}
		if subs.KBLayout != "kb" || len(subs.Language) != 1 || len(subs.Decisions) != 1 || len(subs.Architecture) != 2 {
			t.Fatalf("unexpected subscription-service view: %+v", subs.UnreadableFiles)
		}
	}

	// 2. acf-factory itself
	devRoot := "/Users/gabriel/Dev"
	self, err := ReadRepo(devRoot, "acf-factory")
	if err != nil {
		t.Fatalf("read acf-factory: %v", err)
	}
	if !self.ACFInstalled || self.ACFVersion != "0.2.5" || self.ReadOnly {
		t.Fatalf("unexpected self version metadata: installed=%v ver=%q ro=%v", self.ACFInstalled, self.ACFVersion, self.ReadOnly)
	}
	if self.KBLayout != "acf-project/kb" || len(self.Language) != 9 || len(self.Decisions) < 14 {
		t.Fatalf("unexpected self KB counts: layout=%s lang=%d dec=%d", self.KBLayout, len(self.Language), len(self.Decisions))
	}
	if len(self.UnreadableFiles) != 0 {
		t.Fatalf("expected 0 unreadable files in acf-factory, got %+v", self.UnreadableFiles)
	}
	if !self.LocalChecksFound {
		t.Fatal("expected local-checks.sh found in acf-factory")
	}
}

func TestReadRepoUnknownNewerVersionMalformedAndCrossRepoLinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoA := filepath.Join(root, "repo-a")
	repoB := filepath.Join(root, "repo-b")
	_ = os.MkdirAll(filepath.Join(repoA, "acf"), 0o755)
	_ = os.MkdirAll(filepath.Join(repoA, "acf-project", "kb", "decisions"), 0o755)
	_ = os.MkdirAll(filepath.Join(repoA, "acf-project", "kb", "language"), 0o755)
	_ = os.MkdirAll(filepath.Join(repoB, "acf-project", "kb", "language"), 0o755)

	_ = os.WriteFile(filepath.Join(repoA, "acf", "VERSION"), []byte("9.0.0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoA, "acf-project", "kb", "decisions", "ADR-001-bad.md"), []byte("no frontmatter here"), 0o644)
	_ = os.WriteFile(filepath.Join(repoA, "acf-project", "kb", "decisions", "ADR-002-unknown-status.md"),
		[]byte("---\nid: ADR-002\ntype: decision\nstatus: Mystery\n---\n# Bad status\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoA, "acf-project", "kb", "language", "core.md"),
		[]byte("---\nid: lang-core\ntype: language\nstatus: confirmed\n---\n# Core\nSee [[repo-b:shared]] and [[missing-note]].\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoB, "acf-project", "kb", "language", "shared.md"),
		[]byte("---\nid: lang-shared\ntype: language\nstatus: confirmed\n---\n# Shared\n"), 0o644)

	view, err := ReadRepo(root, "repo-a")
	if err != nil {
		t.Fatalf("ReadRepo: %v", err)
	}
	if !view.ReadOnly || !strings.Contains(view.Warning, "read-only") {
		t.Fatalf("expected read-only warning for 9.0.0, got ro=%v warn=%q", view.ReadOnly, view.Warning)
	}
	if len(view.UnreadableFiles) != 2 {
		t.Fatalf("expected 2 unreadable files, got %+v", view.UnreadableFiles)
	}
	if len(view.BrokenLinks) != 1 || view.BrokenLinks[0].Target != "missing-note" {
		t.Fatalf("expected only missing-note broken (cross-repo resolved), got %+v", view.BrokenLinks)
	}
	fp1, err := RepoFingerprint(root, "repo-a")
	if err != nil || fp1 == "" {
		t.Fatalf("expected fingerprint, got %q %v", fp1, err)
	}
}

func TestInstallOrUpgradeContainerizedOnly(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "app")
	_ = os.MkdirAll(repo, 0o755)

	fr := &fakeRunner{res: sessions.ExecResult{ExitCode: 0, Stdout: "Installed"}}
	svc, err := NewService(Options{DataDir: t.TempDir(), Runner: fr})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Fresh install executes strictly via runner.ExecInSession.
	res, err := svc.InstallOrUpgrade(context.Background(), InstallRequest{
		ClientID: "acme", ClientRoot: root, RepoRelPath: "app", SessionID: "s1", Profile: "brownfield", RunConfigure: true,
	})
	if err != nil {
		t.Fatalf("InstallOrUpgrade: %v", err)
	}
	if res.InstalledVersion != "0.2.5" || res.Upgraded || len(fr.execs) != 1 {
		t.Fatalf("unexpected install result/execs: %+v %+v", res, fr.execs)
	}
	cmd := fr.execs[0]
	if len(cmd) != 7 || cmd[0] != "sh" || cmd[1] != "-c" || cmd[3] != "_" || cmd[4] != "/work/app" || cmd[5] != "brownfield" || !strings.Contains(cmd[2], "--source-dir \"$bdir\"") {
		t.Fatalf("expected positional-arg install script without shell interpolation, got %+v", cmd)
	}
	if len(fr.starts) != 1 || fr.starts[0].Harness != clients.HarnessClaude || fr.starts[0].TicketID != "acf-configure" {
		t.Fatalf("expected configure skill session launched, got %+v", fr.starts)
	}

	// Refuse unrequested upgrade when acf/VERSION already exists.
	_ = os.MkdirAll(filepath.Join(repo, "acf"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "acf", "VERSION"), []byte("0.2.4\n"), 0o644)
	if _, err := svc.InstallOrUpgrade(context.Background(), InstallRequest{
		ClientID: "acme", ClientRoot: root, RepoRelPath: "app", SessionID: "s1", Upgrade: false,
	}); !errors.Is(err, ErrUpgradeRefused) {
		t.Fatalf("expected ErrUpgradeRefused, got %v", err)
	}

	// Traversal rejected.
	if _, _, err := RepoACFVersion(root, "../escape"); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("expected ErrPathEscape, got %v", err)
	}
}
