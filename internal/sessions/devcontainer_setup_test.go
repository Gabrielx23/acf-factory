package sessions

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/clients"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newTestSetupManager(t *testing.T) (*Manager, *clients.Store, string, *fakeRuntime) {
	t.Helper()
	store, root := setupTestClient(t, "acme")
	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{})
	must(t, err)
	return mgr, store, root, rt
}

func TestHasDevcontainer(t *testing.T) {
	_, root := setupTestClient(t, "acme")

	if has, err := HasDevcontainer(root, "repo-a"); err != nil || has {
		t.Fatalf("HasDevcontainer(missing) = (%v, %v), want (false, nil)", has, err)
	}

	// Empty .devcontainer directory without devcontainer.json still reports false.
	must(t, os.MkdirAll(filepath.Join(root, "repo-a", ".devcontainer"), 0o755))
	if has, err := HasDevcontainer(root, "repo-a"); err != nil || has {
		t.Fatalf("HasDevcontainer(empty .devcontainer) = (%v, %v), want (false, nil)", has, err)
	}

	dcFile := filepath.Join(root, "repo-a", ".devcontainer", "devcontainer.json")
	must(t, os.WriteFile(dcFile, []byte(`{"image":"node:24"}`), 0o644))
	if has, err := HasDevcontainer(root, "repo-a"); err != nil || !has {
		t.Fatalf("HasDevcontainer(present) = (%v, %v), want (true, nil)", has, err)
	}

	// Empty repoRelPath checks client root directly.
	if hasRoot, err := HasDevcontainer(root, ""); err != nil || hasRoot {
		t.Fatalf("HasDevcontainer(root) = (%v, %v), want (false, nil)", hasRoot, err)
	}

	// Directory, non-regular file (FIFO), and escaping/dangling/cross-repo symlinks fail closed.
	must(t, os.MkdirAll(filepath.Join(root, "repo-b", ".devcontainer", "devcontainer.json"), 0o755))
	must(t, os.MkdirAll(filepath.Join(root, "repo-fifo", ".devcontainer"), 0o755))
	must(t, syscall.Mkfifo(filepath.Join(root, "repo-fifo", ".devcontainer", "devcontainer.json"), 0o644))

	outside := filepath.Join(t.TempDir(), "outside.json")
	must(t, os.WriteFile(outside, []byte(`{}`), 0o644))
	for _, tc := range []struct {
		repo, link, target string
		makeParent         bool
	}{
		{"repo-escape", ".devcontainer/devcontainer.json", outside, true},
		{"repo-escape-dir", ".devcontainer", t.TempDir(), false},
		{"repo-dangling", ".devcontainer/devcontainer.json", "missing.json", true},
		{"repo-cross", ".devcontainer/devcontainer.json", filepath.Join("..", "..", "repo-a", ".devcontainer", "devcontainer.json"), true},
	} {
		dir := filepath.Join(root, tc.repo)
		if tc.makeParent {
			dir = filepath.Join(dir, ".devcontainer")
		}
		must(t, os.MkdirAll(dir, 0o755))
		must(t, os.Symlink(tc.target, filepath.Join(root, tc.repo, tc.link)))
	}

	for _, bad := range []string{"repo-b", "repo-fifo", "repo-escape", "repo-escape-dir", "repo-dangling", "repo-cross", "../escape", "/tmp", "does-not-exist"} {
		if _, err := HasDevcontainer(root, bad); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("HasDevcontainer(%q) expected ErrInvalidRequest, got %v", bad, err)
		}
	}
}

func TestStartDevcontainerSetupLaunchesFixedTaskOnDefaultBaseImage(t *testing.T) {
	mgr, store, _, rt := newTestSetupManager(t)
	ctx := context.Background()

	sess, err := mgr.StartDevcontainerSetup(ctx, "acme", "repo-a")
	if err != nil {
		t.Fatalf("StartDevcontainerSetup(claude): %v", err)
	}
	if sess.State != StateRunning || sess.Harness != clients.HarnessClaude || sess.Image != "acf-session:local" || sess.ReadOnly || sess.ContainerWorkDir != "/work/repo-a" || sess.TicketID != devcontainerSetupTicketID {
		t.Fatalf("unexpected setup session: %+v", sess)
	}
	if len(rt.startedSpecs) != 1 {
		t.Fatalf("expected 1 started container, got %d", len(rt.startedSpecs))
	}
	spec := rt.startedSpecs[0]
	if spec.ReadOnlyWork || spec.Image != "acf-session:local" || spec.WorkDir != "/work/repo-a" || !spec.Tty || !spec.OpenStdin {
		t.Fatalf("unexpected container spec: %+v", spec)
	}
	if len(spec.Cmd) != 2 || spec.Cmd[0] != "claude" || spec.Cmd[1] != DevcontainerSetupPrompt {
		t.Fatalf("unexpected claude setup cmd: %v", spec.Cmd)
	}
	if !strings.Contains(spec.Cmd[1], ".devcontainer/devcontainer.json") || !strings.Contains(spec.Cmd[1], "Do not run git commit") {
		t.Fatalf("setup prompt missing required instructions: %q", spec.Cmd[1])
	}

	// Verify Agy default harness client also launches with fixed prompt and dbus env cleared.
	agyRoot := filepath.Join(canonicalTempDir(t), "agy-client")
	if err := os.MkdirAll(filepath.Join(agyRoot, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(clients.Profile{
		ID:               "agy-co",
		Name:             "Agy Co",
		Root:             agyRoot,
		DefaultHarness:   clients.HarnessAgy,
		DefaultBaseImage: "acf-agy-base:local",
		LoginVolumes:     map[clients.Harness]string{clients.HarnessAgy: "acf-login-agy-co"},
		Limits:           clients.ResourceLimits{MemoryMB: 2048, CPUs: 2, PIDs: 512},
		Allowlist:        clients.DefaultAllowlist(clients.HarnessAgy),
	}); err != nil {
		t.Fatalf("store.Create(agy-co): %v", err)
	}

	agySess, err := mgr.StartDevcontainerSetup(ctx, "agy-co", "app")
	if err != nil {
		t.Fatalf("StartDevcontainerSetup(agy): %v", err)
	}
	if agySess.Harness != clients.HarnessAgy || agySess.Image != "acf-agy-base:local" {
		t.Fatalf("unexpected agy setup session: %+v", agySess)
	}
	agySpec := rt.startedSpecs[1]
	if len(agySpec.Cmd) != 2 || agySpec.Cmd[0] != "agy" || agySpec.Cmd[1] != DevcontainerSetupPrompt {
		t.Fatalf("unexpected agy setup cmd: %v", agySpec.Cmd)
	}
	if v, ok := agySpec.Env["DBUS_SESSION_BUS_ADDRESS"]; !ok || v != "" {
		t.Fatalf("expected DBUS_SESSION_BUS_ADDRESS='', got %q (present=%t)", v, ok)
	}
}

func TestStartDevcontainerSetupRejectsExistingUnlessRegenerate(t *testing.T) {
	mgr, _, root, rt := newTestSetupManager(t)
	ctx := context.Background()

	dcDir := filepath.Join(root, "repo-a", ".devcontainer")
	must(t, os.MkdirAll(dcDir, 0o755))
	must(t, os.WriteFile(filepath.Join(dcDir, "devcontainer.json"), []byte(`{"image":"golang:1.24"}`), 0o644))

	if _, err := mgr.StartDevcontainerSetup(ctx, "acme", "repo-a"); !errors.Is(err, ErrDevcontainerExists) {
		t.Fatalf("expected ErrDevcontainerExists, got %v", err)
	}
	if len(rt.startedSpecs) != 0 {
		t.Fatalf("expected 0 started containers when devcontainer.json exists, got %d", len(rt.startedSpecs))
	}

	sess, err := mgr.StartDevcontainerSetup(ctx, "acme", "repo-a", WithRegenerate())
	if err != nil {
		t.Fatalf("StartDevcontainerSetup(WithRegenerate): %v", err)
	}
	if sess.State != StateRunning || len(rt.startedSpecs) != 1 {
		t.Fatalf("expected setup session on regenerate, got sess=%+v specs=%d", sess, len(rt.startedSpecs))
	}
}

func TestStartDevcontainerSetupNoAutoCommit(t *testing.T) {
	mgr, _, root, _ := newTestSetupManager(t)
	repoDir := filepath.Join(root, "repo-git")
	must(t, os.MkdirAll(repoDir, 0o755))
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append(append([]string{"-C", repoDir}, staticGitFlags...), args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	must(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# demo\n"), 0o644))
	runGit("add", "README.md")
	runGit("commit", "-m", "initial")

	if _, err := mgr.StartDevcontainerSetup(context.Background(), "acme", "repo-git"); err != nil {
		t.Fatalf("StartDevcontainerSetup: %v", err)
	}
	if count := runGit("rev-list", "--count", "HEAD"); count != "1" {
		t.Fatalf("expected commit count to remain 1 (no auto-commit), got %s", count)
	}
	if status := runGit("status", "--porcelain"); status != "" {
		t.Fatalf("expected clean git status after setup launch, got %q", status)
	}
}

func TestStartDevcontainerSetupValidationAndWriteLock(t *testing.T) {
	mgr, store, root, _ := newTestSetupManager(t)
	ctx := context.Background()

	if _, err := mgr.StartDevcontainerSetup(ctx, " ", "repo-a"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty clientID: expected ErrInvalidRequest, got %v", err)
	}
	if _, err := mgr.StartDevcontainerSetup(ctx, "missing", "repo-a"); !errors.Is(err, clients.ErrClientNotFound) {
		t.Fatalf("missing client: expected ErrClientNotFound, got %v", err)
	}
	if _, err := mgr.StartDevcontainerSetup(ctx, "acme", "../escape"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("traversal repoRelPath: expected ErrInvalidRequest, got %v", err)
	}

	// Setup session acquires write lock on repo-a.
	if _, err := mgr.StartDevcontainerSetup(ctx, "acme", "repo-a"); err != nil {
		t.Fatalf("first StartDevcontainerSetup: %v", err)
	}
	if _, err := mgr.Start(ctx, StartRequest{ClientID: "acme", WorkDir: "repo-a"}); !errors.Is(err, ErrWriteLockHeld) {
		t.Fatalf("expected ErrWriteLockHeld on repo-a during setup session, got %v", err)
	}

	// Missing DefaultBaseImage fails closed.
	noImgRoot := filepath.Join(canonicalTempDir(t), "no-img")
	if err := os.MkdirAll(filepath.Join(noImgRoot, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(clients.Profile{
		ID:             "no-img",
		Name:           "No Img",
		Root:           noImgRoot,
		DefaultHarness: clients.HarnessClaude,
		LoginVolumes:   map[clients.Harness]string{clients.HarnessClaude: "vol-no-img"},
		Limits:         clients.ResourceLimits{MemoryMB: 2048, CPUs: 2, PIDs: 512},
		Allowlist:      clients.DefaultAllowlist(clients.HarnessClaude),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.StartDevcontainerSetup(ctx, "no-img", "repo"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("missing DefaultBaseImage: expected ErrInvalidRequest, got %v", err)
	}

	// Removing client root marks the profile broken and fails closed.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.StartDevcontainerSetup(ctx, "acme", "repo-b"); !errors.Is(err, ErrClientBroken) {
		t.Fatalf("broken client: expected ErrClientBroken, got %v", err)
	}
}
