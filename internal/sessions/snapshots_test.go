package sessions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
)

func TestSnapshotsCaptureDiffRestoreAndExcludes(t *testing.T) {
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
	clientRoot := canon()
	projDir := filepath.Join(clientRoot, "notes-app")
	if err := os.MkdirAll(filepath.Join(projDir, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "remove-me.txt"), []byte("bye\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "node_modules", "pkg", "index.js"), []byte("skip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "big.bin"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	cStore, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: homeDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cStore.Create(clients.Profile{
		ID: "acme", Name: "Acme", Root: clientRoot,
		Projects: []clients.Project{{
			Path: "notes-app", Kind: clients.ProjectPlainFolder,
			SnapshotExcludes: []string{"*.log"}, SnapshotMaxFileBytes: 1024,
		}},
		DefaultHarness: clients.HarnessClaude,
		Allowlist:      []string{"api.anthropic.com:443"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "debug.log"), []byte("ignore\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	auditStore, err := audit.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()

	sm, err := NewSnapshotManager(dataDir, cStore, auditStore)
	if err != nil {
		t.Fatal(err)
	}
	defer sm.Close()

	startSnap, err := sm.CaptureSnapshot(ctx, SnapshotRequest{ClientID: "acme", ProjectPath: "notes-app", SessionID: "s1", Kind: "start"})
	if err != nil {
		t.Fatalf("capture start: %v", err)
	}
	if startSnap.FileCount != 2 {
		t.Fatalf("expected 2 included files, got %d (%+v)", startSnap.FileCount, startSnap.Skipped)
	}
	if !slices.ContainsFunc(startSnap.Skipped, func(sf SkippedFile) bool { return sf.Path == "big.bin" && sf.Reason == "exceeds size limit" }) {
		t.Fatalf("expected big.bin skipped for size limit, got %+v", startSnap.Skipped)
	}
	// Never create .git or snapshot files inside project dir.
	if IsGitRepo(projDir) {
		t.Fatal("plain folder must not become git repo")
	}
	if _, err := os.Stat(filepath.Join(projDir, "snapshots")); err == nil {
		t.Fatal("snapshots must not exist inside project folder")
	}

	// Mutate project files.
	if err := os.WriteFile(filepath.Join(projDir, "README.md"), []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "added.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(projDir, "remove-me.txt"))

	fpNow, _, err := sm.CurrentFingerprint("acme", "notes-app")
	if err != nil {
		t.Fatal(err)
	}
	if fpNow == startSnap.Fingerprint {
		t.Fatal("fingerprint must change after file edits")
	}

	doneSnap, err := sm.CaptureSnapshot(ctx, SnapshotRequest{ClientID: "acme", ProjectPath: "notes-app", SessionID: "s1", Kind: "done"})
	if err != nil {
		t.Fatal(err)
	}
	diff, err := sm.DiffSnapshots(ctx, startSnap.ID, doneSnap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(diff.Entries) != 3 || !strings.Contains(diff.Text, "+hello world") {
		t.Fatalf("unexpected diff: %+v", diff)
	}

	// Locked restore must fail.
	if _, err := sm.RestoreSnapshot(ctx, startSnap.ID, func(string) bool { return true }); !errors.Is(err, ErrSnapshotLocked) {
		t.Fatalf("expected ErrSnapshotLocked, got %v", err)
	}

	// Unlocked restore reverts edits, restores deleted file, removes added file, and audits.
	if _, err := sm.RestoreSnapshot(ctx, startSnap.ID, func(string) bool { return false }); err != nil {
		t.Fatalf("restore: %v", err)
	}
	gotReadme, _ := os.ReadFile(filepath.Join(projDir, "README.md"))
	if string(gotReadme) != "hello\n" {
		t.Fatalf("expected README reverted, got %q", gotReadme)
	}
	if _, err := os.Stat(filepath.Join(projDir, "added.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expected added.txt removed on restore")
	}
	if _, err := os.Stat(filepath.Join(projDir, "remove-me.txt")); err != nil {
		t.Fatal("expected remove-me.txt restored")
	}
	evs, err := auditStore.Query(ctx, audit.Filter{Kind: audit.KindSnapshotRestore})
	if err != nil || len(evs) != 1 {
		t.Fatalf("expected 1 snapshot.restore audit event, got %v (%v)", evs, err)
	}
}
