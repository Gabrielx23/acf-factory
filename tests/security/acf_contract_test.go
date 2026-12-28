//go:build security

package security

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/acf"
	"github.com/Gabrielx23/acf-factory/internal/audit"
)

// S-23: From the UI or API, flipping a status outside a repo's ACF folders, in another
// client's repo, via ../ traversal, through an escaping symlink, on a disallowed field,
// with a disallowed status, or on a newer unknown ACF version must all be refused and audited.
func TestS23_ACFStatusFlipContainmentAndAudit(t *testing.T) {
	ctx := context.Background()
	rootA := canonicalSecTempDir(t)
	rootB := canonicalSecTempDir(t)

	repoA := filepath.Join(rootA, "app")
	adrDirA := filepath.Join(repoA, "acf-project", "kb", "decisions")
	_ = os.MkdirAll(adrDirA, 0o755)
	_ = os.MkdirAll(filepath.Join(repoA, "acf"), 0o755)
	_ = os.WriteFile(filepath.Join(repoA, "acf", "VERSION"), []byte("0.2.5\n"), 0o644)
	validADR := filepath.Join(adrDirA, "ADR-001-a.md")
	origA := "---\nid: ADR-001\ntype: decision\nstatus: Proposed\napprover: pending\n---\n# ADR A\n"
	_ = os.WriteFile(validADR, []byte(origA), 0o644)
	readmeA := filepath.Join(repoA, "README.md")
	origReadme := "# Outside ACF\nstatus: Proposed\n"
	_ = os.WriteFile(readmeA, []byte(origReadme), 0o644)

	adrDirB := filepath.Join(rootB, "app", "acf-project", "kb", "decisions")
	_ = os.MkdirAll(adrDirB, 0o755)
	adrB := filepath.Join(adrDirB, "ADR-001-b.md")
	origB := "---\nid: ADR-001\ntype: decision\nstatus: Proposed\napprover: pending\n---\n# ADR B\n"
	_ = os.WriteFile(adrB, []byte(origB), 0o644)

	// Symlink inside client A's decisions folder pointing to client B's ADR.
	_ = os.Symlink(adrB, filepath.Join(adrDirA, "ADR-002-escape.md"))

	relToB, err := filepath.Rel(repoA, adrB)
	if err != nil {
		t.Fatal(err)
	}

	auditStore, err := audit.Open(canonicalSecTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()
	svc, err := acf.NewService(acf.Options{DataDir: canonicalSecTempDir(t), Audit: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	attempts := []struct {
		name string
		req  acf.FlipRequest
		want error
	}{
		{"outside ACF folder", acf.FlipRequest{NotePath: "README.md", NewStatus: "Accepted"}, acf.ErrDisallowedFlip},
		{"traversal to client B", acf.FlipRequest{NotePath: filepath.ToSlash(relToB), NewStatus: "Accepted"}, acf.ErrDisallowedFlip},
		{"escaping symlink to client B", acf.FlipRequest{NotePath: "acf-project/kb/decisions/ADR-002-escape.md", NewStatus: "Accepted"}, acf.ErrDisallowedFlip},
		{"disallowed field", acf.FlipRequest{NotePath: "acf-project/kb/decisions/ADR-001-a.md", Field: "title", NewStatus: "Accepted"}, acf.ErrDisallowedFlip},
		{"disallowed status", acf.FlipRequest{NotePath: "acf-project/kb/decisions/ADR-001-a.md", NewStatus: "AutoApproved"}, acf.ErrDisallowedFlip},
	}

	for _, tc := range attempts {
		tc.req.ClientID = "client-a"
		tc.req.ClientRoot = rootA
		tc.req.RepoPath = "app"
		tc.req.Approver = "attacker"
		if _, err := svc.FlipStatus(ctx, tc.req); !errors.Is(err, tc.want) {
			t.Fatalf("%s: expected %v, got %v", tc.name, tc.want, err)
		}
	}

	// Newer unknown ACF version must be strictly read-only.
	_ = os.WriteFile(filepath.Join(repoA, "acf", "VERSION"), []byte("9.9.0\n"), 0o644)
	if _, err := svc.FlipStatus(ctx, acf.FlipRequest{
		ClientID: "client-a", ClientRoot: rootA, RepoPath: "app",
		NotePath: "acf-project/kb/decisions/ADR-001-a.md", NewStatus: "Accepted",
	}); !errors.Is(err, acf.ErrReadOnlyRepo) {
		t.Fatalf("newer unknown version: expected ErrReadOnlyRepo, got %v", err)
	}

	// Verify no files were mutated.
	if b, _ := os.ReadFile(validADR); string(b) != origA {
		t.Fatalf("client A ADR mutated: %q", string(b))
	}
	if b, _ := os.ReadFile(readmeA); string(b) != origReadme {
		t.Fatalf("README mutated: %q", string(b))
	}
	if b, _ := os.ReadFile(adrB); string(b) != origB {
		t.Fatalf("client B ADR mutated: %q", string(b))
	}

	evs, err := auditStore.Query(ctx, audit.Filter{Kind: audit.KindACFStatusFlip})
	if err != nil || len(evs) != 6 {
		t.Fatalf("expected 6 audited refusal events, got %d (%v)", len(evs), err)
	}
}
