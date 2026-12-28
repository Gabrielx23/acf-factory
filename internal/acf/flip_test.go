package acf

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/audit"
)

func TestFlipStatusMinimalConflictReadOnlyAndS23(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "proj")
	adrDir := filepath.Join(repo, "acf-project", "kb", "decisions")
	langDir := filepath.Join(repo, "acf-project", "kb", "language")
	_ = os.MkdirAll(adrDir, 0o755)
	_ = os.MkdirAll(langDir, 0o755)
	_ = os.MkdirAll(filepath.Join(repo, "acf"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "acf", "VERSION"), []byte("0.2.5\n"), 0o644)

	adrPath := filepath.Join(adrDir, "ADR-001-test.md")
	_ = os.WriteFile(adrPath, []byte("---\nid: ADR-001\ntype: decision\ncontext: core\nstatus: Proposed\napprover: pending\nupdated: 2026-12-20\n---\n\n# ADR-001: Test\n\nBody stays intact.\n"), 0o644)

	langPath := filepath.Join(langDir, "core.md")
	_ = os.WriteFile(langPath, []byte("---\nid: lang-core\ntype: language\nstatus: unconfirmed\napprover: pending\nupdated: 2026-12-20\n---\n\n# Core\n\n## Widget\n\n- **Definition:** Thing.\n- **Status:** unconfirmed\n"), 0o644)

	outside := filepath.Join(root, "outside.md")
	_ = os.WriteFile(outside, []byte("---\nstatus: Proposed\n---\n"), 0o644)

	// Symlink inside decisions pointing outside repo.
	_ = os.Symlink(outside, filepath.Join(adrDir, "ADR-999-link.md"))

	auditStore, err := audit.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()
	svc, err := NewService(Options{DataDir: t.TempDir(), Audit: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Load hash then flip ADR to Accepted.
	view, err := ReadRepo(root, "proj")
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.FlipStatus(ctx, FlipRequest{
		ClientID: "acme", ClientRoot: root, RepoPath: "proj",
		NotePath:  "acf-project/kb/decisions/ADR-001-test.md",
		NewStatus: "Accepted", Approver: "Gabriel", ExpectedHash: view.Decisions[0].SHA256,
	})
	if err != nil {
		t.Fatalf("FlipStatus accept: %v", err)
	}
	if res.Note.Status != "Accepted" || !strings.Contains(res.Note.Content, "Body stays intact.") {
		t.Fatalf("unexpected flipped ADR: %+v", res.Note)
	}

	// Stale hash returns ErrConflict and reloads.
	confRes, err := svc.FlipStatus(ctx, FlipRequest{
		ClientID: "acme", ClientRoot: root, RepoPath: "proj",
		NotePath:  "acf-project/kb/decisions/ADR-001-test.md",
		NewStatus: "Rejected", Approver: "Gabriel", ExpectedHash: view.Decisions[0].SHA256,
	})
	if !errors.Is(err, ErrConflict) || !confRes.Conflict || confRes.Note == nil {
		t.Fatalf("expected ErrConflict with reloaded note, got %+v %v", confRes, err)
	}

	// Term confirmation updates only term status line.
	termRes, err := svc.FlipStatus(ctx, FlipRequest{
		ClientID: "acme", ClientRoot: root, RepoPath: "proj",
		NotePath: "acf-project/kb/language/core.md",
		TermName: "Widget", NewStatus: "confirmed", Approver: "Gabriel",
	})
	if err != nil {
		t.Fatalf("FlipStatus term: %v", err)
	}
	if !strings.Contains(termRes.Note.Content, "- **Status:** confirmed") {
		t.Fatalf("expected term confirmed, got %s", termRes.Note.Content)
	}
	if _, err := svc.FlipStatus(ctx, FlipRequest{
		ClientID: "acme", ClientRoot: root, RepoPath: "proj",
		NotePath:  "acf-project/kb/decisions/ADR-001-test.md",
		NewStatus: "Superseded by [[ADR-002]]", Approver: "Gabriel",
	}); err != nil {
		t.Fatalf("expected valid Superseded by [[ADR-002]] allowed, got %v", err)
	}

	// S-23 refusals: traversal, outside ACF folder, escaping symlink, non-status field, disallowed status.
	for _, bad := range []FlipRequest{
		{NotePath: "../../outside.md", NewStatus: "Accepted"},
		{NotePath: "README.md", NewStatus: "Accepted"},
		{NotePath: "acf-project/kb/decisions/ADR-999-link.md", NewStatus: "Accepted"},
		{NotePath: "acf-project/kb/decisions/ADR-001-test.md", Field: "title", NewStatus: "Accepted"},
		{NotePath: "acf-project/kb/decisions/ADR-001-test.md", NewStatus: "Bogus"},
	} {
		bad.ClientID = "acme"
		bad.ClientRoot = root
		bad.RepoPath = "proj"
		if _, err := svc.FlipStatus(ctx, bad); !errors.Is(err, ErrDisallowedFlip) {
			t.Fatalf("expected ErrDisallowedFlip for %+v, got %v", bad, err)
		}
	}

	// Newer unknown ACF version AND non-semver version refuse flips.
	for _, ver := range []string{"9.9.0", "next", "0.1.0"} {
		_ = os.WriteFile(filepath.Join(repo, "acf", "VERSION"), []byte(ver+"\n"), 0o644)
		if _, err := svc.FlipStatus(ctx, FlipRequest{
			ClientID: "acme", ClientRoot: root, RepoPath: "proj",
			NotePath: "acf-project/kb/decisions/ADR-001-test.md", NewStatus: "Rejected",
		}); !errors.Is(err, ErrReadOnlyRepo) {
			t.Fatalf("version %q: expected ErrReadOnlyRepo, got %v", ver, err)
		}
	}

	// Restore valid version and test YAML frontmatter injection & intra-repo symlink bypass (S-23).
	_ = os.WriteFile(filepath.Join(repo, "acf", "VERSION"), []byte("0.2.5\n"), 0o644)
	charterPath := filepath.Join(repo, "acf-project", "ACF_CHARTER.md")
	_ = os.WriteFile(charterPath, []byte("---\nstatus: Proposed\n---\n"), 0o644)
	intraLink := filepath.Join(adrDir, "ADR-888-intra.md")
	_ = os.Symlink(charterPath, intraLink)
	for _, bad := range []FlipRequest{
		{NotePath: "acf-project/kb/decisions/ADR-888-intra.md", NewStatus: "Accepted"},
		{NotePath: "acf-project/kb/decisions/ADR-001-test.md", NewStatus: "Superseded by [[ADR-002]]\ninjected: true"},
		{NotePath: "acf-project/kb/decisions/ADR-001-test.md", NewStatus: "Accepted", Approver: "Gabriel\n---\n# evil"},
		{NotePath: "acf-project/kb/decisions/ADR-001-test.md", NewStatus: "Superseded by arbitrary text"},
	} {
		bad.ClientID = "acme"
		bad.ClientRoot = root
		bad.RepoPath = "proj"
		if _, err := svc.FlipStatus(ctx, bad); !errors.Is(err, ErrDisallowedFlip) {
			t.Fatalf("expected ErrDisallowedFlip for %+v, got %v", bad, err)
		}
	}

	evs, err := auditStore.Query(ctx, audit.Filter{Kind: audit.KindACFStatusFlip})
	if err != nil || len(evs) < 14 {
		t.Fatalf("expected applied + refused flip audit events, got %d (%v)", len(evs), err)
	}
}
