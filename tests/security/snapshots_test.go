//go:build security

package security

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

// S-25: Plain-folder snapshots must live strictly under <data-dir>/snapshots/, never inside
// the project directory, and overlapping dataDir/client roots must be rejected.
func TestS25_PlainFolderSnapshotsPrivateAndNeverMounted(t *testing.T) {
	ctx := context.Background()
	dataDir := canonicalSecTempDir(t)
	homeDir := canonicalSecTempDir(t)
	clientRoot := canonicalSecTempDir(t)
	projDir := filepath.Join(clientRoot, "plain-proj")
	_ = os.MkdirAll(projDir, 0o755)
	_ = os.WriteFile(filepath.Join(projDir, "doc.txt"), []byte("secret-plain-data\n"), 0o644)

	cStore, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: homeDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cStore.Create(clients.Profile{
		ID: "client-a", Name: "Client A", Root: clientRoot,
		Projects:       []clients.Project{{Path: "plain-proj", Kind: clients.ProjectPlainFolder}},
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
	sm, err := sessions.NewSnapshotManager(dataDir, cStore, auditStore)
	if err != nil {
		t.Fatal(err)
	}
	defer sm.Close()

	sn, err := sm.CaptureSnapshot(ctx, sessions.SnapshotRequest{
		ClientID: "client-a", ProjectPath: "plain-proj", SessionID: "sess-a", Kind: "start",
	})
	if err != nil {
		t.Fatalf("CaptureSnapshot: %v", err)
	}
	if sn.FileCount != 1 {
		t.Fatalf("expected 1 snapshotted file, got %d", sn.FileCount)
	}

	// Ensure no .git or snapshot files were written inside the project folder.
	if sessions.IsGitRepo(projDir) {
		t.Fatal("plain folder must never contain .git")
	}
	if entries, err := os.ReadDir(projDir); err != nil || len(entries) != 1 || entries[0].Name() != "doc.txt" {
		t.Fatalf("unexpected entries in plain folder: %+v (%v)", entries, err)
	}

	// Ensure snapshot data actually lives under <data-dir>/snapshots/.
	if entries, err := os.ReadDir(filepath.Join(dataDir, "snapshots", "client-a")); err != nil || len(entries) == 0 {
		t.Fatalf("expected private snapshot storage under %s/snapshots/client-a, got %+v (%v)", dataDir, entries, err)
	}

	// Reject a SnapshotManager whose dataDir overlaps the client root.
	badSm, err := sessions.NewSnapshotManager(filepath.Join(clientRoot, ".factory-data"), cStore, auditStore)
	if err != nil {
		t.Fatal(err)
	}
	defer badSm.Close()
	if _, err := badSm.CaptureSnapshot(ctx, sessions.SnapshotRequest{ClientID: "client-a", ProjectPath: "plain-proj", Kind: "manual"}); !errors.Is(err, sessions.ErrSnapshotOverlap) {
		t.Fatalf("expected ErrSnapshotOverlap for overlapping dataDir, got %v", err)
	}

	// Verify snapshots dir is strictly outside clientRoot (so container bind mount of clientRoot never exposes it).
	if strings.HasPrefix(filepath.Join(dataDir, "snapshots"), clientRoot+string(filepath.Separator)) {
		t.Fatal("snapshot directory must never reside inside clientRoot")
	}
}
