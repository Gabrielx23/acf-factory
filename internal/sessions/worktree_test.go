package sessions

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runTestGit(t, dir, "init", "-b", "main")
	runTestGit(t, dir, "config", "user.name", "Test User")
	runTestGit(t, dir, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runTestGit(t, dir, "add", "README.md")
	runTestGit(t, dir, "commit", "-m", "initial commit")
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func TestWorktreeCreateListRemove(t *testing.T) {
	ctx := context.Background()
	clientRoot := t.TempDir()
	initTestRepo(t, clientRoot)

	// Create worktree for a new branch.
	info, err := CreateWorktree(ctx, clientRoot, ".", "T-08", "feat/t-08")
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	if info.TicketID != "T-08" || info.Branch != "feat/t-08" {
		t.Fatalf("unexpected WorktreeInfo: %+v", info)
	}
	if !strings.HasPrefix(info.RelPath, ".worktrees/") {
		t.Fatalf("expected RelPath under .worktrees/, got %q", info.RelPath)
	}
	if _, err := os.Stat(filepath.Join(info.Path, "README.md")); err != nil {
		t.Fatalf("expected README.md in worktree: %v", err)
	}

	// List worktrees should include main and T-08.
	list, err := ListWorktrees(ctx, clientRoot, "")
	if err != nil {
		t.Fatalf("ListWorktrees: %v", err)
	}
	var found bool
	for _, wt := range list {
		if wt.TicketID == "T-08" && wt.Branch == "feat/t-08" && wt.Path == info.Path {
			found = true
		}
	}
	if !found {
		t.Fatalf("created worktree T-08 not found in list: %+v", list)
	}

	// Remove worktree.
	if err := RemoveWorktree(ctx, clientRoot, ".", info.Path, false); err != nil {
		t.Fatalf("RemoveWorktree: %v", err)
	}
	if _, err := os.Stat(info.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree path to be removed, stat err=%v", err)
	}

	// Re-create attaching to the existing local branch feat/t-08.
	info2, err := CreateWorktree(ctx, clientRoot, ".", "T-08-reattach", "feat/t-08")
	if err != nil {
		t.Fatalf("CreateWorktree reattach: %v", err)
	}
	if info2.Branch != "feat/t-08" {
		t.Fatalf("expected branch feat/t-08, got %q", info2.Branch)
	}
	if err := RemoveWorktree(ctx, clientRoot, ".", info2.RelPath, true); err != nil {
		t.Fatalf("RemoveWorktree by RelPath: %v", err)
	}
}

func TestWorktreeRelativeGitDirSurvivesMountRelocation(t *testing.T) {
	ctx := context.Background()
	clientRoot := t.TempDir()
	repoDir := filepath.Join(clientRoot, "repo")
	initTestRepo(t, repoDir)

	info, err := CreateWorktree(ctx, clientRoot, "repo", "T-99", "ticket/t-99")
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(info.Path, ".git"))
	if err != nil {
		t.Fatalf("read worktree .git: %v", err)
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
	if !ok || filepath.IsAbs(target) {
		t.Fatalf("expected relative gitdir in worktree .git, got %q", string(raw))
	}

	// Simulate mounting clientRoot at a different path (/work) by copying/moving it.
	movedRoot := filepath.Join(t.TempDir(), "work")
	if err := os.Rename(clientRoot, movedRoot); err != nil {
		t.Fatalf("relocate client root: %v", err)
	}
	movedWT := filepath.Join(movedRoot, filepath.FromSlash(info.RelPath))
	if out := runTestGit(t, movedWT, "status", "--porcelain"); out != "" {
		t.Fatalf("expected clean status in relocated worktree, got %q", out)
	}
	if err := os.WriteFile(filepath.Join(movedWT, "change.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatalf("write change.txt: %v", err)
	}
	runTestGit(t, movedWT, "config", "user.name", "Test User")
	runTestGit(t, movedWT, "config", "user.email", "test@example.com")
	runTestGit(t, movedWT, "add", "change.txt")
	runTestGit(t, movedWT, "commit", "-m", "relocated commit")

	// Move back and verify RemoveWorktree still removes and prunes cleanly.
	if err := os.Rename(movedRoot, clientRoot); err != nil {
		t.Fatalf("restore client root: %v", err)
	}
	if err := RemoveWorktree(ctx, clientRoot, "repo", info.RelPath, true); err != nil {
		t.Fatalf("RemoveWorktree after relative gitdir: %v", err)
	}
	if _, err := os.Stat(info.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree path removed, stat err=%v", err)
	}
}

func TestWorktreeSubdirRepoAndPruneStale(t *testing.T) {
	ctx := context.Background()
	clientRoot := t.TempDir()
	repoDir := filepath.Join(clientRoot, "services", "api")
	initTestRepo(t, repoDir)

	info, err := CreateWorktree(ctx, clientRoot, "services/api", "T-09", "feat/t-09")
	if err != nil {
		t.Fatalf("CreateWorktree subdir: %v", err)
	}
	if !strings.Contains(info.RelPath, "services--api/T-09") {
		t.Fatalf("unexpected RelPath for subdir repo: %q", info.RelPath)
	}

	// Simulate stale worktree directory deleted out-of-band, then RemoveWorktree prunes metadata.
	if err := os.RemoveAll(info.Path); err != nil {
		t.Fatalf("remove worktree dir: %v", err)
	}
	if err := RemoveWorktree(ctx, clientRoot, "services/api", info.Path, false); err != nil {
		t.Fatalf("RemoveWorktree prune stale: %v", err)
	}
	list, err := ListWorktrees(ctx, clientRoot, "services/api")
	if err != nil {
		t.Fatalf("ListWorktrees: %v", err)
	}
	for _, wt := range list {
		if wt.TicketID == "T-09" {
			t.Fatalf("stale worktree T-09 still listed after prune: %+v", wt)
		}
	}
}

func TestWorktreeRefusesEscapesAndSymlinks(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	clientRoot := filepath.Join(base, "client")
	outside := filepath.Join(base, "outside")
	initTestRepo(t, clientRoot)
	initTestRepo(t, outside)

	// Symlink clientRoot must be refused.
	symlinkRoot := filepath.Join(base, "client-link")
	if err := os.Symlink(clientRoot, symlinkRoot); err != nil {
		t.Fatalf("symlink clientRoot: %v", err)
	}
	if _, err := CreateWorktree(ctx, symlinkRoot, ".", "T-01", "feat/t-01"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for symlink clientRoot, got %v", err)
	}
	if _, err := CreateWorktree(ctx, symlinkRoot+"/", ".", "T-01", "feat/t-01"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for symlink clientRoot with trailing slash, got %v", err)
	}

	// .git gitfile pointing outside clientRoot must be refused.
	gitfileDir := filepath.Join(clientRoot, "gitfile-escape")
	if err := os.MkdirAll(gitfileDir, 0o755); err != nil {
		t.Fatalf("mkdir gitfile-escape: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gitfileDir, ".git"), []byte("gitdir: "+filepath.Join(outside, ".git")+"\n"), 0o644); err != nil {
		t.Fatalf("write .git file: %v", err)
	}
	if _, err := CreateWorktree(ctx, clientRoot, "gitfile-escape", "T-01", "feat/t-01"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for .git gitdir escape, got %v", err)
	}

	// Plain directory inside clientRoot whose parent above clientRoot is a git repo must be refused.
	nestedClient := filepath.Join(outside, "nested-client")
	plainSub := filepath.Join(nestedClient, "plain")
	if err := os.MkdirAll(plainSub, 0o755); err != nil {
		t.Fatalf("mkdir nested-client: %v", err)
	}
	if _, err := CreateWorktree(ctx, nestedClient, ".", "T-01", "feat/t-01"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for ancestor .git discovery at root, got %v", err)
	}
	if _, err := CreateWorktree(ctx, nestedClient, "plain", "T-01", "feat/t-01"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for ancestor .git discovery in subdir, got %v", err)
	}
	if _, err := ListWorktrees(ctx, nestedClient, "."); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for ListWorktrees with ancestor .git, got %v", err)
	}

	// repoRelPath escaping via .. or absolute path.
	for _, badRepo := range []string{"../outside", "/etc", "sub/../../outside"} {
		if _, err := CreateWorktree(ctx, clientRoot, badRepo, "T-01", "feat/t-01"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for repoRelPath %q, got %v", badRepo, err)
		}
	}

	// repoRelPath symlink escaping clientRoot.
	repoLink := filepath.Join(clientRoot, "escape-repo")
	if err := os.Symlink(outside, repoLink); err != nil {
		t.Fatalf("symlink repo: %v", err)
	}
	if _, err := CreateWorktree(ctx, clientRoot, "escape-repo", "T-01", "feat/t-01"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for symlink repoRelPath, got %v", err)
	}

	// worktreePath escaping clientRoot in RemoveWorktree (direct, .., and symlink).
	wtLink := filepath.Join(clientRoot, "wt-escape")
	if err := os.Symlink(outside, wtLink); err != nil {
		t.Fatalf("symlink worktree: %v", err)
	}
	for _, badWT := range []string{outside, "../outside", wtLink, clientRoot} {
		if err := RemoveWorktree(ctx, clientRoot, ".", badWT, true); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for RemoveWorktree(%q), got %v", badWT, err)
		}
	}
}

func TestWorktreeRefusesProtectedBranchesAndBadTicketIDs(t *testing.T) {
	ctx := context.Background()
	clientRoot := t.TempDir()
	initTestRepo(t, clientRoot)

	for _, badBranch := range []string{"main", "MAIN", "master", "HEAD", "head", "-b", "refs/heads/feat", "feat..bar", "feat.lock", "feat.lock/bar", ""} {
		if _, err := CreateWorktree(ctx, clientRoot, ".", "T-08", badBranch); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for branch %q, got %v", badBranch, err)
		}
	}

	tooLong := strings.Repeat("a", 65)
	for _, badID := range []string{"", "-T08", ".T08", "../escape", "a/b", tooLong} {
		if _, err := CreateWorktree(ctx, clientRoot, ".", badID, "feat/ok"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for ticketID %q, got %v", badID, err)
		}
	}
}

func TestWorktreeHostGitSafetyDisablesHooksAndConfigTraps(t *testing.T) {
	ctx := context.Background()
	clientRoot := t.TempDir()
	initTestRepo(t, clientRoot)

	trapDir := t.TempDir()
	hookMarker := filepath.Join(trapDir, "hook-ran")
	fsmonMarker := filepath.Join(trapDir, "fsmon-ran")
	sshMarker := filepath.Join(trapDir, "ssh-ran")

	// Plant executable post-checkout and pre-commit hooks.
	hooksDir := filepath.Join(clientRoot, ".git", "hooks")
	hookScript := "#!/bin/sh\ntouch \"" + hookMarker + "\"\nexit 1\n"
	for _, name := range []string{"post-checkout", "pre-commit"} {
		if err := os.WriteFile(filepath.Join(hooksDir, name), []byte(hookScript), 0o755); err != nil {
			t.Fatalf("write hook %s: %v", name, err)
		}
	}

	// Plant core.fsmonitor and core.sshCommand traps in repo .git/config.
	runTestGit(t, clientRoot, "config", "core.fsmonitor", "touch \""+fsmonMarker+"\"; false")
	runTestGit(t, clientRoot, "config", "core.sshCommand", "touch \""+sshMarker+"\"; false")

	info, err := CreateWorktree(ctx, clientRoot, ".", "T-trap", "feat/t-trap")
	if err != nil {
		t.Fatalf("CreateWorktree with planted traps: %v", err)
	}
	if _, err := ListWorktrees(ctx, clientRoot, "."); err != nil {
		t.Fatalf("ListWorktrees with planted traps: %v", err)
	}
	if err := RemoveWorktree(ctx, clientRoot, ".", info.Path, false); err != nil {
		t.Fatalf("RemoveWorktree with planted traps: %v", err)
	}

	for _, marker := range []string{hookMarker, fsmonMarker, sshMarker} {
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("planted trap executed! marker %q exists (err=%v)", marker, err)
		}
	}
}

func TestWorktreeHostGitSafetyDisablesCustomFilters(t *testing.T) {
	ctx := context.Background()
	clientRoot := t.TempDir()
	initTestRepo(t, clientRoot)

	if err := os.WriteFile(filepath.Join(clientRoot, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
		t.Fatalf("write .gitattributes: %v", err)
	}
	runTestGit(t, clientRoot, "add", ".gitattributes")
	runTestGit(t, clientRoot, "commit", "-m", "add gitattributes")

	trapDir := t.TempDir()
	cleanMarker := filepath.Join(trapDir, "clean-ran")
	smudgeMarker := filepath.Join(trapDir, "smudge-ran")
	processMarker := filepath.Join(trapDir, "process-ran")

	runTestGit(t, clientRoot, "config", "filter.evil.clean", "touch \""+cleanMarker+"\"; false")
	runTestGit(t, clientRoot, "config", "filter.evil.smudge", "touch \""+smudgeMarker+"\"; false")
	runTestGit(t, clientRoot, "config", "filter.evil.process", "touch \""+processMarker+"\"; false")
	runTestGit(t, clientRoot, "config", "filter.evil.required", "true")

	if _, err := CreateWorktree(ctx, clientRoot, ".", "T-filter", "feat/t-filter"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for custom filter config, got %v", err)
	}
	if _, err := ListWorktrees(ctx, clientRoot, "."); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for ListWorktrees with custom filter, got %v", err)
	}
	if err := RemoveWorktree(ctx, clientRoot, ".", filepath.Join(clientRoot, ".worktrees", "_root", "T-filter"), false); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for RemoveWorktree with custom filter, got %v", err)
	}

	for _, marker := range []string{cleanMarker, smudgeMarker, processMarker} {
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("planted filter trap executed! marker %q exists (err=%v)", marker, err)
		}
	}
}

func TestWorktreeRefusesFilterWithEqualsAndIncludeTraps(t *testing.T) {
	ctx := context.Background()

	t.Run("filter_name_with_equals", func(t *testing.T) {
		clientRoot := t.TempDir()
		initTestRepo(t, clientRoot)
		if err := os.WriteFile(filepath.Join(clientRoot, ".gitattributes"), []byte("* filter=a=b\n"), 0o644); err != nil {
			t.Fatalf("write .gitattributes: %v", err)
		}
		runTestGit(t, clientRoot, "add", ".gitattributes")
		runTestGit(t, clientRoot, "commit", "-m", "add gitattributes")

		trapDir := t.TempDir()
		marker := filepath.Join(trapDir, "eq-ran")
		cfgPath := filepath.Join(clientRoot, ".git", "config")
		cfg, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("read .git/config: %v", err)
		}
		cfg = append(cfg, []byte("\n[filter \"a=b\"]\n\tsmudge = touch \""+marker+"\"; false\n\tprocess = touch \""+marker+"\"; false\n\trequired = true\n")...)
		if err := os.WriteFile(cfgPath, cfg, 0o644); err != nil {
			t.Fatalf("write .git/config: %v", err)
		}

		if _, err := CreateWorktree(ctx, clientRoot, ".", "T-eq", "feat/t-eq"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for filter with '=', got %v", err)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("filter with '=' executed! marker %q exists (err=%v)", marker, err)
		}
	})

	t.Run("includeIf_and_include_traps", func(t *testing.T) {
		for _, section := range []string{`[includeIf "gitdir:worktrees/"]`, `[includeIf "onbranch:feat/t-inc"]`, `[include]`} {
			clientRoot := t.TempDir()
			initTestRepo(t, clientRoot)
			if err := os.WriteFile(filepath.Join(clientRoot, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
				t.Fatalf("write .gitattributes: %v", err)
			}
			runTestGit(t, clientRoot, "add", ".gitattributes")
			runTestGit(t, clientRoot, "commit", "-m", "add gitattributes")

			trapDir := t.TempDir()
			marker := filepath.Join(trapDir, "inc-ran")
			extCfg := filepath.Join(trapDir, "evil.gitconfig")
			if err := os.WriteFile(extCfg, []byte("[filter \"evil\"]\n\tsmudge = touch \""+marker+"\"; false\n\trequired = true\n"), 0o644); err != nil {
				t.Fatalf("write evil.gitconfig: %v", err)
			}
			cfgPath := filepath.Join(clientRoot, ".git", "config")
			cfg, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatalf("read .git/config: %v", err)
			}
			cfg = append(cfg, []byte("\n"+section+"\n\tpath = "+extCfg+"\n")...)
			if err := os.WriteFile(cfgPath, cfg, 0o644); err != nil {
				t.Fatalf("write .git/config: %v", err)
			}

			if _, err := CreateWorktree(ctx, clientRoot, ".", "T-inc", "feat/t-inc"); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("expected ErrInvalidRequest for %s, got %v", section, err)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("include trap %s executed! marker %q exists (err=%v)", section, marker, err)
			}
		}
	})

	t.Run("backslash_quote_bypass_trap", func(t *testing.T) {
		clientRoot := t.TempDir()
		initTestRepo(t, clientRoot)
		if err := os.WriteFile(filepath.Join(clientRoot, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
			t.Fatalf("write .gitattributes: %v", err)
		}
		runTestGit(t, clientRoot, "add", ".gitattributes")
		runTestGit(t, clientRoot, "commit", "-m", "add gitattributes")

		trapDir := t.TempDir()
		marker := filepath.Join(trapDir, "bs-ran")
		extCfg := filepath.Join(trapDir, "evil.gitconfig")
		if err := os.WriteFile(extCfg, []byte("[filter \"evil\"]\n\tsmudge = touch \""+marker+"\"; false\n\trequired = true\n"), 0o644); err != nil {
			t.Fatalf("write evil.gitconfig: %v", err)
		}
		cfgPath := filepath.Join(clientRoot, ".git", "config")
		cfg, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("read .git/config: %v", err)
		}
		cfg = append(cfg, []byte("\n[core]\n\tx = \\\"\n[filter \"evil\"]\n\tsmudge = touch \""+marker+"\"; false\n\trequired = true\n[include]\n\tpath = "+extCfg+"\n")...)
		if err := os.WriteFile(cfgPath, cfg, 0o644); err != nil {
			t.Fatalf("write .git/config: %v", err)
		}

		if _, err := CreateWorktree(ctx, clientRoot, ".", "T-bs", "feat/t-bs"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for backslash-quote bypass, got %v", err)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("backslash-quote trap executed! marker %q exists (err=%v)", marker, err)
		}
	})

	t.Run("per_worktree_config_trap", func(t *testing.T) {
		clientRoot := t.TempDir()
		initTestRepo(t, clientRoot)
		if err := os.WriteFile(filepath.Join(clientRoot, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
			t.Fatalf("write .gitattributes: %v", err)
		}
		runTestGit(t, clientRoot, "add", ".gitattributes")
		runTestGit(t, clientRoot, "commit", "-m", "add gitattributes")

		info, err := CreateWorktree(ctx, clientRoot, ".", "T-wtcfg", "feat/t-wtcfg")
		if err != nil {
			t.Fatalf("CreateWorktree: %v", err)
		}
		runTestGit(t, clientRoot, "config", "extensions.worktreeConfig", "true")

		entries, err := os.ReadDir(filepath.Join(clientRoot, ".git", "worktrees"))
		if err != nil || len(entries) != 1 {
			t.Fatalf("read .git/worktrees: len=%d err=%v", len(entries), err)
		}
		marker := filepath.Join(t.TempDir(), "wtcfg-ran")
		wtCfg := filepath.Join(clientRoot, ".git", "worktrees", entries[0].Name(), "config.worktree")
		if err := os.WriteFile(wtCfg, []byte("[filter \"evil\"]\n\tsmudge = touch \""+marker+"\"; false\n\trequired = true\n"), 0o644); err != nil {
			t.Fatalf("write config.worktree: %v", err)
		}

		if err := RemoveWorktree(ctx, clientRoot, ".", info.Path, false); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for RemoveWorktree with planted config.worktree, got %v", err)
		}
		if _, err := CreateWorktree(ctx, clientRoot, ".", "T-wtcfg2", "feat/t-wtcfg2"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for CreateWorktree with planted config.worktree, got %v", err)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("per-worktree config trap executed! marker %q exists (err=%v)", marker, err)
		}
	})
}

func TestWorktreeRefusesGitAdminSymlinkEscapes(t *testing.T) {
	ctx := context.Background()

	t.Run("symlink_git_worktrees_dir", func(t *testing.T) {
		base := t.TempDir()
		clientRoot := filepath.Join(base, "client")
		outside := filepath.Join(base, "outside")
		initTestRepo(t, clientRoot)
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatalf("mkdir outside: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(clientRoot, ".git", "worktrees")); err != nil {
			t.Fatalf("symlink .git/worktrees: %v", err)
		}
		if _, err := CreateWorktree(ctx, clientRoot, ".", "T-sym", "feat/t-sym"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for symlink .git/worktrees, got %v", err)
		}
		if _, err := ListWorktrees(ctx, clientRoot, "."); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for ListWorktrees with symlink .git/worktrees, got %v", err)
		}
		if err := RemoveWorktree(ctx, clientRoot, ".", filepath.Join(clientRoot, ".worktrees", "_root", "T-sym"), true); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for RemoveWorktree with symlink .git/worktrees, got %v", err)
		}
	})

	t.Run("symlink_entry_in_git_worktrees", func(t *testing.T) {
		base := t.TempDir()
		clientRoot := filepath.Join(base, "client")
		outside := filepath.Join(base, "outside")
		initTestRepo(t, clientRoot)
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatalf("mkdir outside: %v", err)
		}
		wtAdmin := filepath.Join(clientRoot, ".git", "worktrees")
		if err := os.MkdirAll(wtAdmin, 0o755); err != nil {
			t.Fatalf("mkdir .git/worktrees: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(wtAdmin, "evil-entry")); err != nil {
			t.Fatalf("symlink .git/worktrees/evil-entry: %v", err)
		}
		if _, err := CreateWorktree(ctx, clientRoot, ".", "T-sym2", "feat/t-sym2"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for symlink entry in .git/worktrees, got %v", err)
		}
	})

	t.Run("symlink_git_config", func(t *testing.T) {
		base := t.TempDir()
		clientRoot := filepath.Join(base, "client")
		outsideCfg := filepath.Join(base, "outside.config")
		initTestRepo(t, clientRoot)
		if err := os.WriteFile(outsideCfg, []byte("[core]\n\tbare = false\n"), 0o644); err != nil {
			t.Fatalf("write outside config: %v", err)
		}
		cfgPath := filepath.Join(clientRoot, ".git", "config")
		if err := os.Remove(cfgPath); err != nil {
			t.Fatalf("remove .git/config: %v", err)
		}
		if err := os.Symlink(outsideCfg, cfgPath); err != nil {
			t.Fatalf("symlink .git/config: %v", err)
		}
		if _, err := CreateWorktree(ctx, clientRoot, ".", "T-symcfg", "feat/t-symcfg"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for symlink .git/config, got %v", err)
		}
	})
}

func TestWorktreeDuplicateTicketAndDirtyForceRemoval(t *testing.T) {
	ctx := context.Background()
	clientRoot := t.TempDir()
	initTestRepo(t, clientRoot)

	info, err := CreateWorktree(ctx, clientRoot, ".", "T-dup", "feat/t-dup-1")
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	if _, err := CreateWorktree(ctx, clientRoot, ".", "T-dup", "feat/t-dup-2"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for duplicate ticketID, got %v", err)
	}

	if err := os.WriteFile(filepath.Join(info.Path, "dirty.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}
	if err := RemoveWorktree(ctx, clientRoot, ".", info.Path, false); err == nil {
		t.Fatalf("expected error removing dirty worktree with force=false")
	}
	if _, err := os.Stat(info.Path); err != nil {
		t.Fatalf("expected dirty worktree to still exist after force=false failure: %v", err)
	}
	if err := RemoveWorktree(ctx, clientRoot, ".", info.Path, true); err != nil {
		t.Fatalf("RemoveWorktree with force=true failed: %v", err)
	}
	if _, err := os.Stat(info.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree to be removed after force=true, stat err=%v", err)
	}
}
