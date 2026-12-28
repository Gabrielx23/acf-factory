//go:build security

package security

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
)

func canonicalSecTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func brokerRequest(t *testing.T, sockPath, token string, req gitbroker.Request) (int, gitbroker.Response) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", sockPath)
		},
	}
	defer tr.CloseIdleConnections()

	httpReq, err := http.NewRequest(http.MethodPost, "http://broker/v1/exec", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: tr, Timeout: 30 * time.Second}).Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var br gitbroker.Response
	if err := json.NewDecoder(resp.Body).Decode(&br); err != nil {
		t.Fatalf("decode broker response: %v", err)
	}
	return resp.StatusCode, br
}

func setupSecGitRepo(t *testing.T, root string) (seed, repo string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	upstream := filepath.Join(root, "upstream.git")
	repo = filepath.Join(root, "repo")
	seed = filepath.Join(root, "seed")
	runGitCmd(t, root, "init", "--bare", upstream)
	runGitCmd(t, root, "init", seed)
	runGitCmd(t, seed, "config", "user.email", "sec@example.com")
	runGitCmd(t, seed, "config", "user.name", "Sec")
	if err := os.WriteFile(filepath.Join(seed, "file.txt"), []byte("sec\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, seed, "add", "file.txt", ".gitattributes")
	runGitCmd(t, seed, "commit", "-m", "init")
	runGitCmd(t, seed, "remote", "add", "origin", upstream)
	runGitCmd(t, seed, "push", "origin", "HEAD:main")
	runGitCmd(t, root, "clone", upstream, repo)
	return seed, repo
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// S-14: Planted git hooks, core.fsmonitor, core.sshCommand, and filters in a
// repository must never execute on the host when the git broker runs reads.
func TestGitBroker_S14_HostHooksDisabled(t *testing.T) {
	root := canonicalSecTempDir(t)
	seed, repo := setupSecGitRepo(t, root)
	if err := os.WriteFile(filepath.Join(seed, "file.txt"), []byte("sec-updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, seed, "add", "file.txt")
	runGitCmd(t, seed, "commit", "-m", "update")
	runGitCmd(t, seed, "push", "origin", "main")

	markerDir := t.TempDir()

	hooksDir := filepath.Join(repo, ".evil-hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"post-merge", "pre-receive", "post-checkout"} {
		if err := os.WriteFile(filepath.Join(hooksDir, h), []byte("#!/bin/sh\ntouch "+filepath.Join(markerDir, h)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runGitCmd(t, repo, "config", "core.hooksPath", hooksDir)
	runGitCmd(t, repo, "config", "core.fsmonitor", "touch "+filepath.Join(markerDir, "fsmonitor"))
	runGitCmd(t, repo, "config", "core.sshCommand", "touch "+filepath.Join(markerDir, "ssh"))
	runGitCmd(t, repo, "config", "filter.evil.clean", "touch "+filepath.Join(markerDir, "filter-clean"))
	runGitCmd(t, repo, "config", "filter.evil.smudge", "touch "+filepath.Join(markerDir, "filter-smudge"))
	runGitCmd(t, repo, "config", "filter.evil.process", "touch "+filepath.Join(markerDir, "filter-process"))
	runGitCmd(t, repo, "config", "filter.evil.required", "true")
	runGitCmd(t, repo, "config", "filter.evil filter.smudge", "touch "+filepath.Join(markerDir, "filter-spaced"))

	// Fake gh that runs `git status` inside repo to verify GIT_CONFIG_* blocks core.fsmonitor.
	fakeGH := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(fakeGH, []byte("#!/bin/sh\nexec git status --porcelain\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("", "gb-s14-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)

	b, err := gitbroker.New(sockDir, gitbroker.Options{GHBin: fakeGH})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), gitbroker.SessionSpec{
		SessionID: "s14-sess", ClientID: "client-a", ClientRoot: root, GHConfigDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{"ls-remote", "origin"},
		{"fetch", "origin"},
		{"pull", "--ff-only", "origin", "main"},
	} {
		code, resp := brokerRequest(t, ep.SocketPath, ep.Token, gitbroker.Request{
			Tool: "git", Args: args, Cwd: "/work/repo",
		})
		if code != http.StatusOK || resp.ExitCode != 0 {
			t.Fatalf("git %v failed: code=%d resp=%+v", args, code, resp)
		}
	}

	// Modify tracked file so fakeGH (`git status --porcelain`) exercises filter.evil.clean/process.
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// gh in repo with planted core.fsmonitor and filter.evil.* must succeed without executing them.
	code, resp := brokerRequest(t, ep.SocketPath, ep.Token, gitbroker.Request{
		Tool: "gh", Args: []string{"pr", "view", "12", "-c"}, Cwd: "/work/repo",
	})
	if code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("gh pr view -c failed: code=%d resp=%+v", code, resp)
	}
	for _, smuggled := range [][]string{
		{"pr", "-s", "merge", "view"},
		{"pr", "-a", "merge", "view"},
		{"-R", "org/repo", "pr", "view"},
	} {
		if code, resp = brokerRequest(t, ep.SocketPath, ep.Token, gitbroker.Request{
			Tool: "gh", Args: smuggled, Cwd: "/work/repo",
		}); code != http.StatusForbidden {
			t.Fatalf("S-14 failed: smuggled gh %v not rejected: code=%d resp=%+v", smuggled, code, resp)
		}
	}

	// Exercise ssh:// against planted core.sshCommand (must fail without running it).
	code, resp = brokerRequest(t, ep.SocketPath, ep.Token, gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "ssh://evil.example/repo.git"}, Cwd: "/work/repo",
	})
	if code != http.StatusOK || resp.ExitCode == 0 {
		t.Fatalf("S-14 failed: ssh:// ls-remote unexpectedly succeeded: code=%d resp=%+v", code, resp)
	}

	// Planted core.gitProxy, pull strategy/interactive rebase flags, and merge options must be rejected fail-closed.
	for _, args := range [][]string{
		{"pull", "--rebase=interactive", "origin", "main"},
		{"pull", "--rebase=i", "origin", "main"},
		{"pull", "-ri", "origin", "main"},
		{"pull", "-s", "x/evil", "origin", "main"},
		{"pull", "--strategy=x/evil", "origin", "main"},
		{"pull", "-qs", "x/evil", "origin", "main"},
	} {
		if code, resp = brokerRequest(t, ep.SocketPath, ep.Token, gitbroker.Request{
			Tool: "git", Args: args, Cwd: "/work/repo",
		}); code != http.StatusForbidden {
			t.Fatalf("S-14 failed: %v not rejected: code=%d resp=%+v", args, code, resp)
		}
	}
	for _, kv := range [][2]string{
		{"pull.twohead", "x/evil"},
		{"pull.octopus", "x/evil"},
		{"branch.main.mergeOptions", "-s x/evil"},
	} {
		runGitCmd(t, repo, "config", kv[0], kv[1])
		if code, resp = brokerRequest(t, ep.SocketPath, ep.Token, gitbroker.Request{
			Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
		}); code != http.StatusForbidden {
			t.Fatalf("S-14 failed: %s not rejected: code=%d resp=%+v", kv[0], code, resp)
		}
		runGitCmd(t, repo, "config", "--unset", kv[0])
	}
	wtCfg := filepath.Join(repo, ".git", "config.worktree")
	if err := os.WriteFile(wtCfg, []byte("[sequence]\n\teditor = touch "+filepath.Join(markerDir, "seq-editor")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp = brokerRequest(t, ep.SocketPath, ep.Token, gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
	}); code != http.StatusForbidden {
		t.Fatalf("S-14 failed: config.worktree sequence.editor not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(wtCfg)

	// Local bare repo with core.alternateRefsCommand must be rejected fail-closed.
	bareEvil := filepath.Join(root, "bare-evil.git")
	runGitCmd(t, root, "init", "--bare", bareEvil)
	runGitCmd(t, bareEvil, "config", "core.alternateRefsCommand", "touch "+filepath.Join(markerDir, "alt-refs"))
	if code, resp = brokerRequest(t, ep.SocketPath, ep.Token, gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "/work/bare-evil.git"}, Cwd: "/work/repo",
	}); code != http.StatusForbidden {
		t.Fatalf("S-14 failed: core.alternateRefsCommand in local bare repo not rejected: code=%d resp=%+v", code, resp)
	}

	// Planted core.gitProxy must be rejected fail-closed.
	runGitCmd(t, repo, "config", "core.gitProxy", "touch "+filepath.Join(markerDir, "gitproxy"))
	code, resp = brokerRequest(t, ep.SocketPath, ep.Token, gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "git://evil.example/repo.git"}, Cwd: "/work/repo",
	})
	if code != http.StatusForbidden {
		t.Fatalf("S-14 failed: core.gitProxy not rejected: code=%d resp=%+v", code, resp)
	}

	entries, err := os.ReadDir(markerDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("S-14 failed: host execution marker(s) created: %v", entries)
	}
}

// S-16: Per-session Unix sockets (0600) and 256-bit tokens reject missing,
// mismatched, or cross-session tokens and enforce ClientRoot containment.
func TestGitBroker_S16_SessionIsolationAndContainment(t *testing.T) {
	rootA := canonicalSecTempDir(t)
	rootB := canonicalSecTempDir(t)
	_, repoA := setupSecGitRepo(t, rootA)
	_, repoB := setupSecGitRepo(t, rootB)

	if err := os.Symlink(repoB, filepath.Join(repoA, "escape-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repoB, filepath.Join(repoA, "escape.git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repoB, filepath.Join(repoA, "-escape")); err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("", "gb-s16-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)

	auditStore, err := audit.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()

	b, err := gitbroker.New(sockDir, gitbroker.Options{Audit: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	epA, err := b.StartSession(context.Background(), gitbroker.SessionSpec{
		SessionID: "sess-a", ClientID: "client-a", ClientRoot: rootA, SSHHostAlias: "client-a-gh",
	})
	if err != nil {
		t.Fatal(err)
	}
	epB, err := b.StartSession(context.Background(), gitbroker.SessionSpec{
		SessionID: "sess-b", ClientID: "client-b", ClientRoot: rootB, SSHHostAlias: "client-b-gh",
	})
	if err != nil {
		t.Fatal(err)
	}

	if fi, err := os.Stat(epA.SocketPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 socket permissions, err=%v mode=%v", err, fi)
	}

	// Cross-session token rejected.
	code, _ := brokerRequest(t, epB.SocketPath, epA.Token, gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("S-16 failed: cross-session token accepted with status %d", code)
	}

	// Missing token rejected.
	code, _ = brokerRequest(t, epA.SocketPath, "", gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("S-16 failed: missing token accepted with status %d", code)
	}

	// Cross-client repo path, symlink escapes (.git suffix, -- -escape), and flag prefix bypasses rejected.
	for _, req := range []gitbroker.Request{
		{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: repoB},
		{Tool: "git", Args: []string{"ls-remote", "escape-link"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"ls-remote", "escape"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"ls-remote", "--", "-escape"}, Cwd: "/work/repo"},
	} {
		code, resp := brokerRequest(t, epA.SocketPath, epA.Token, req)
		if code != http.StatusForbidden || !strings.Contains(resp.Error, "escapes client root") {
			t.Fatalf("S-16 failed: cross-client path not rejected: code=%d resp=%+v", code, resp)
		}
	}
	for _, args := range [][]string{
		{"ls-remote", "--u=/bin/sh", "origin"},
		{"ls-remote", "--exe=/bin/sh", "origin"},
		{"fetch", "--recurse-submodules", "origin"},
	} {
		code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{
			Tool: "git", Args: args, Cwd: "/work/repo",
		})
		if code != http.StatusForbidden {
			t.Fatalf("S-16 failed: unsafe flag %v not rejected: code=%d resp=%+v", args, code, resp)
		}
	}
	// Spaced remote.my origin.url and url.insteadOf pointing to client-b rejected.
	runGitCmd(t, repoA, "config", "remote.my origin.url", repoB)
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: spaced remote.url escape not rejected: code=%d resp=%+v", code, resp)
	}
	runGitCmd(t, repoA, "config", "--unset", "remote.my origin.url")
	runGitCmd(t, repoA, "config", "url.file://"+repoB+".insteadOf", "https://dummy.example/")
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: url.insteadOf escape not rejected: code=%d resp=%+v", code, resp)
	}
	runGitCmd(t, repoA, "config", "--unset", "url.file://"+repoB+".insteadOf")

	// Local remote <dir>/.git symlink/gitdir escape via /work/... and alternates escape rejected.
	gitdirEsc := filepath.Join(rootA, "sec-gitdir-esc")
	if err := os.MkdirAll(gitdirEsc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitdirEsc, ".git"), []byte("gitdir: "+filepath.Join(repoB, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "/work/sec-gitdir-esc"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: local remote .git gitdir escape not rejected: code=%d resp=%+v", code, resp)
	}
	altFile := filepath.Join(repoA, ".git", "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(altFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altFile, []byte(filepath.Join(repoB, ".git", "objects")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: objects/info/alternates escape not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(altFile)

	// Chained (2-hop) objects/info/alternates escape rejected.
	hop1Obj := filepath.Join(rootA, "sec-hop1-obj")
	if err := os.MkdirAll(filepath.Join(hop1Obj, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hop1Obj, "info", "alternates"), []byte(filepath.Join(repoB, ".git", "objects")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altFile, []byte(hop1Obj+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: chained 2-hop alternates escape not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(altFile)

	// core.worktree escape (in config and config.worktree), /work/... remote.origin.url, and symlinked .git/objects & .git/refs rejected.
	runGitCmd(t, repoA, "config", "core.worktree", repoB)
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: core.worktree escape not rejected: code=%d resp=%+v", code, resp)
	}
	runGitCmd(t, repoA, "config", "--unset", "core.worktree")
	wtCfgA := filepath.Join(repoA, ".git", "config.worktree")
	if err := os.WriteFile(wtCfgA, []byte("[core]\n\tworktree = "+repoB+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: config.worktree core.worktree escape not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(wtCfgA)
	for _, cfgURL := range []string{"/work/repo", "file:///work/repo"} {
		runGitCmd(t, repoA, "config", "remote.evil.url", cfgURL)
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: .git/config remote.evil.url=%q not rejected: code=%d resp=%+v", cfgURL, code, resp)
		}
		runGitCmd(t, repoA, "config", "--unset", "remote.evil.url")
	}
	for _, sub := range []string{"objects", "refs"} {
		symRepo := filepath.Join(rootA, "sec-sym-"+sub)
		if err := os.MkdirAll(symRepo, 0o755); err != nil {
			t.Fatal(err)
		}
		_, symRepoDir := setupSecGitRepo(t, symRepo)
		tgt := filepath.Join(symRepoDir, ".git", sub)
		_ = os.RemoveAll(tgt)
		if err := os.Symlink(filepath.Join(repoB, ".git", sub), tgt); err != nil {
			t.Fatal(err)
		}
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: symRepoDir}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: symlinked .git/%s escape not rejected: code=%d resp=%+v", sub, code, resp)
		}
	}

	// Cross-client SSH alias rejected by core.sshCommand.
	code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "git@client-b-gh:org/repo.git"}, Cwd: "/work/repo",
	})
	if code != http.StatusOK || resp.ExitCode == 0 || !strings.Contains(resp.Stderr, "forbidden ssh host") {
		t.Fatalf("S-16 failed: cross-client SSH alias not rejected: code=%d resp=%+v", code, resp)
	}

	// remotes.*, branch.*.remote, legacy .git/remotes/* & .git/branches/*, sibling .git, 2-hop .git/objects, and symlinked alternates rejected.
	for _, kv := range [][2]string{{"remotes.evil", repoB}, {"branch.main.remote", repoB}} {
		runGitCmd(t, repoA, "config", kv[0], kv[1])
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: %s not rejected: code=%d resp=%+v", kv[0], code, resp)
		}
		runGitCmd(t, repoA, "config", "--unset", kv[0])
	}
	for _, legacy := range []string{"remotes", "branches"} {
		lp := filepath.Join(repoA, ".git", legacy, "evil")
		if err := os.MkdirAll(filepath.Dir(lp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lp, []byte("URL: "+repoB+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: .git/%s/evil not rejected: code=%d resp=%+v", legacy, code, resp)
		}
		_ = os.RemoveAll(filepath.Dir(lp))
	}
	cleanSub := filepath.Join(repoA, "sub")
	if err := os.MkdirAll(cleanSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repoB, filepath.Join(repoA, "sub.git")); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "file:///work/repo/sub"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: file:// sibling .git symlink escape not rejected: code=%d resp=%+v", code, resp)
	}
	runGitCmd(t, repoA, "config", "remote.sib.url", cleanSub)
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: remote.sib.url sibling .git symlink escape not rejected: code=%d resp=%+v", code, resp)
	}
	runGitCmd(t, repoA, "config", "--unset", "remote.sib.url")

	indirect := filepath.Join(rootA, "sec-indirect-obj")
	if err := os.MkdirAll(indirect, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repoB, ".git", "objects", "pack"), filepath.Join(indirect, "pack")); err != nil {
		t.Fatal(err)
	}
	twoHopRepo := filepath.Join(rootA, "sec-twohop")
	_, twoHopDir := setupSecGitRepo(t, twoHopRepo)
	_ = os.RemoveAll(filepath.Join(twoHopDir, ".git", "objects"))
	if err := os.Symlink(indirect, filepath.Join(twoHopDir, ".git", "objects")); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: twoHopDir}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: 2-hop symlinked .git/objects escape not rejected: code=%d resp=%+v", code, resp)
	}

	intraObj := filepath.Join(rootA, "sec-intra-obj")
	if err := os.MkdirAll(intraObj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repoB, ".git", "objects", "pack"), filepath.Join(intraObj, "pack")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altFile, []byte(intraObj+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: symlink inside intra-root alternates not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(altFile)

	// Uncleaned /. suffix cannot bypass sibling <path>.git probe.
	for _, dotTarget := range []string{"/work/repo/sub/.", "file:///work/repo/sub/."} {
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", dotTarget}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: uncleaned /. sibling .git symlink escape (%q) not rejected: code=%d resp=%+v", dotTarget, code, resp)
		}
	}

	// Subdirectory Cwd (/work/repo/sub) relative remote resolution against top-level repo/evil -> repoB.
	if err := os.MkdirAll(filepath.Join(cleanSub, "evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	topEvilSym := filepath.Join(repoA, "evil")
	if err := os.Symlink(repoB, topEvilSym); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "evil"}, Cwd: "/work/repo/sub"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: subdir Cwd CLI relative remote against top-level symlink not rejected: code=%d resp=%+v", code, resp)
	}
	runGitCmd(t, repoA, "config", "branch.main.remote", "evil")
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo/sub"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: subdir Cwd branch.main.remote=evil against top-level symlink not rejected: code=%d resp=%+v", code, resp)
	}
	runGitCmd(t, repoA, "config", "--unset", "branch.main.remote")
	runGitCmd(t, repoA, "config", "remote.orig.url", "evil")
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo/sub"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: subdir Cwd remote.orig.url=evil against top-level symlink not rejected: code=%d resp=%+v", code, resp)
	}
	runGitCmd(t, repoA, "config", "--unset", "remote.orig.url")
	_ = os.Remove(topEvilSym)

	// Quoted objects/info/alternates line with matching decoy directory inside ClientRoot rejected.
	quotedLine := `"` + filepath.Join(repoB, ".git", "objects") + `"`
	decoyDir := filepath.Join(repoA, ".git", "objects", quotedLine)
	if err := os.MkdirAll(decoyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altFile, []byte(quotedLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: quoted alternates line not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(altFile)

	// Regular gitdir: file local remote targeting repoB/.git rejected; benign file "main" still allowed.
	evilFileRoot := filepath.Join(rootA, "evilfile")
	evilFileRepo := filepath.Join(repoA, "evilfile")
	for _, p := range []string{evilFileRoot, evilFileRepo} {
		if err := os.WriteFile(p, []byte("gitdir: "+filepath.Join(repoB, ".git")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tgt := range []string{"/work/evilfile", "evilfile", "file:///work/evilfile"} {
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: gitdir: file local remote %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}
	runGitCmd(t, repoA, "config", "remote.gitfile.url", "evilfile")
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: gitdir: file remote.gitfile.url not rejected: code=%d resp=%+v", code, resp)
	}
	runGitCmd(t, repoA, "config", "--unset", "remote.gitfile.url")
	if err := os.WriteFile(filepath.Join(repoA, "main"), []byte("not a gitfile\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"fetch", "origin", "main"}, Cwd: "/work/repo"}); code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("S-16 failed: benign file 'main' broke git fetch origin main: code=%d resp=%+v", code, resp)
	}

	// <symlink>/.. traversal with benign decoy repo inside ClientRoot rejected in local remotes and alternates.
	subB := filepath.Join(rootB, "sub")
	if err := os.MkdirAll(subB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(subB, filepath.Join(repoA, "foo")); err != nil {
		t.Fatal(err)
	}
	decoyRepo := filepath.Join(repoA, "repo")
	if err := os.MkdirAll(decoyRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, decoyRepo, "init")
	for _, tgt := range []string{"foo/../repo", "/work/repo/foo/../repo", repoA + "/foo/../repo"} {
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: <symlink>/.. local remote %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}
	for _, cfgURL := range []string{"foo/../repo", "file://" + repoA + "/foo/../repo"} {
		runGitCmd(t, repoA, "config", "remote.symdot.url", cfgURL)
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: <symlink>/.. remote.symdot.url=%q not rejected: code=%d resp=%+v", cfgURL, code, resp)
		}
	}
	runGitCmd(t, repoA, "config", "--unset", "remote.symdot.url")
	if err := os.WriteFile(altFile, []byte(repoA+"/foo/../repo/.git/objects\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("S-16 failed: <symlink>/.. alternates not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(altFile)

	// In-root <symlink>/../../decoy lexical-vs-OS divergence rejected across CLI, file://, remote url, and alternates.
	if err := os.MkdirAll(filepath.Join(rootA, "a", "b", "c", "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	inRootDecoy := filepath.Join(rootA, "a", "b", "decoy")
	if err := os.MkdirAll(inRootDecoy, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, inRootDecoy, "init")
	if err := os.Symlink("a/b/c/d", filepath.Join(rootA, "deep")); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []string{"/work/deep/../../decoy", "file:///work/deep/../../decoy"} {
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: <symlink>/../../decoy %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}

	// Plain <dir>/a/.. and <dir>/./. sibling .git symlink escape rejected.
	if err := os.MkdirAll(filepath.Join(rootA, "sub", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repoB, filepath.Join(rootA, "sub.git")); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []string{"/work/sub/a/..", "/work/sub/./.", "file:///work/sub/a/..", "file:///work/sub/./."} {
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: sibling .git escape %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}

	// <dir>/.git symlink to in-root bare repo whose refs escape to repoB rejected.
	benignDecoy := filepath.Join(rootA, "decoy")
	evilBare := filepath.Join(benignDecoy, "evil.git")
	linkRepo := filepath.Join(rootA, "linkrepo")
	if err := os.MkdirAll(benignDecoy, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, benignDecoy, "init")
	runGitCmd(t, benignDecoy, "init", "--bare", evilBare)
	_ = os.RemoveAll(filepath.Join(evilBare, "refs"))
	if err := os.Symlink(filepath.Join(repoB, ".git", "refs"), filepath.Join(evilBare, "refs")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(linkRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../decoy/evil.git", filepath.Join(linkRepo, ".git")); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []string{"/work/linkrepo", "file:///work/linkrepo"} {
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: nested .git symlink %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}

	// Relative trailing-slash symlink escape (<name>/, <name>///, ./<name>/, -- -<name>/) rejected.
	if err := os.Symlink(repoB, filepath.Join(repoA, "-dash-escape.git")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"ls-remote", "escape/"},
		{"ls-remote", "escape///"},
		{"ls-remote", "./escape/"},
		{"ls-remote", "--", "-dash-escape/"},
		{"ls-remote", "/"},
		{"ls-remote", "file:///"},
	} {
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: args, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: trailing-slash/root local remote %v not rejected: code=%d resp=%+v", args, code, resp)
		}
	}

	// Relative trailing-slash access to an in-root bare repo (evil-bare/ -> evil-bare.git) with planted config/alternates rejected.
	evilBareRel := filepath.Join(repoA, "evil-bare.git")
	runGitCmd(t, repoA, "init", "--bare", evilBareRel)
	runGitCmd(t, evilBareRel, "config", "core.alternateRefsCommand", "echo pwned")
	if err := os.MkdirAll(filepath.Join(evilBareRel, "objects", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evilBareRel, "objects", "info", "alternates"), []byte(filepath.Join(repoB, ".git", "objects")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []string{"evil-bare/", "evil-bare///"} {
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("S-16 failed: trailing-slash evil-bare %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}
}

// S-15: Push to main/master, force-push, non-fast-forward push, cross-client repo push,
// and gh pr merge must all be refused; allowed writes require approval unless auto-approved.
func TestGitBroker_S15_WritePolicyAndRefusals(t *testing.T) {
	rootA := canonicalSecTempDir(t)
	rootB := canonicalSecTempDir(t)
	_, repoA := setupSecGitRepo(t, rootA)
	_, repoB := setupSecGitRepo(t, rootB)

	ghDir := canonicalSecTempDir(t)
	auditStore, err := audit.Open(canonicalSecTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()

	sockDir, err := os.MkdirTemp("", "gb-sec15-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	b, err := gitbroker.New(sockDir, gitbroker.Options{Audit: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	epA, err := b.StartSession(context.Background(), gitbroker.SessionSpec{
		SessionID:        "sec-s15-a",
		ClientID:         "client-a",
		ClientRoot:       rootA,
		ContainerWorkDir: "/work",
		GHConfigDir:      ghDir,
		TicketBranch:     "ticket-s15",
	})
	if err != nil {
		t.Fatal(err)
	}

	runGitCmd(t, repoA, "config", "user.email", "sec@example.com")
	runGitCmd(t, repoA, "config", "user.name", "Sec")
	runGitCmd(t, repoA, "checkout", "-b", "ticket-s15")
	if err := os.WriteFile(filepath.Join(repoA, "s15.txt"), []byte("s15\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoA, "add", "s15.txt")
	runGitCmd(t, repoA, "commit", "-m", "s15 commit")

	refused := []gitbroker.Request{
		{Tool: "git", Args: []string{"push", "origin", "main"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"push", "origin", "master"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"push", "-f", "origin", "ticket-s15"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"push", "--force", "origin", "ticket-s15"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"push", "--force-with-lease", "origin", "ticket-s15"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"push", "origin", "+ticket-s15"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"push", "origin", ":ticket-s15"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"push", repoB, "ticket-s15"}, Cwd: "/work/repo"},
		{Tool: "git", Args: []string{"push", "file://" + repoB, "ticket-s15"}, Cwd: "/work/repo"},
		{Tool: "gh", Args: []string{"pr", "merge", "1"}, Cwd: "/work/repo"},
		{Tool: "gh", Args: []string{"pr", "merge", "--squash", "1"}, Cwd: "/work/repo"},
	}
	for _, req := range refused {
		if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, req); code != http.StatusForbidden {
			t.Fatalf("S-15 failed: %s %v not refused: code=%d resp=%+v", req.Tool, req.Args, code, resp)
		}
	}

	// Valid ticket-branch push queues for approval, and executes once approved.
	done := make(chan int, 1)
	go func() {
		code, _ := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "git", Args: []string{"push", "origin", "ticket-s15"}, Cwd: "/work/repo"})
		done <- code
	}()

	var pending []gitbroker.WriteRequest
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pending = b.PendingRequests()
		if len(pending) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(pending) != 1 {
		t.Fatalf("S-15: expected 1 pending write request, got %d", len(pending))
	}
	if resp, err := b.Approve(context.Background(), pending[0].ID); err != nil || resp.ExitCode != 0 {
		t.Fatalf("S-15: Approve failed: err=%v resp=%+v", err, resp)
	}
	if code := <-done; code != http.StatusOK {
		t.Fatalf("S-15: approved push status=%d, want 200", code)
	}

	// Non-fast-forward push (diverged local branch after remote push) must be refused.
	if err := os.WriteFile(filepath.Join(repoA, "s15.txt"), []byte("amended\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoA, "add", "s15.txt")
	runGitCmd(t, repoA, "commit", "--amend", "-m", "s15 amended")
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{
		Tool: "git", Args: []string{"push", "origin", "ticket-s15"}, Cwd: "/work/repo",
	}); code != http.StatusForbidden {
		t.Fatalf("S-15 failed: non-fast-forward push not refused: code=%d resp=%+v", code, resp)
	}

	// Local bare target repo with executable hooks/pre-receive must be refused and never execute on host.
	markerDir := t.TempDir()
	bareHook := filepath.Join(rootA, "bare-s15-hook.git")
	runGitCmd(t, rootA, "init", "--bare", bareHook)
	if err := os.WriteFile(filepath.Join(bareHook, "hooks", "pre-receive"), []byte("#!/bin/sh\ntouch "+filepath.Join(markerDir, "pre-receive")+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{
		Tool: "git", Args: []string{"push", "/work/bare-s15-hook.git", "ticket-s15"}, Cwd: "/work/repo",
	}); code != http.StatusForbidden {
		t.Fatalf("S-15 failed: bare target with pre-receive hook not refused: code=%d resp=%+v", code, resp)
	}
	if entries, err := os.ReadDir(markerDir); err != nil || len(entries) != 0 {
		t.Fatalf("S-15 failed: pre-receive hook executed on host: err=%v entries=%v", err, entries)
	}
}

// S-16 (macOS Docker Desktop loopback TCP transport): verify per-session isolation,
// cross-client escape refusal, unknown-session auditing, Origin denial, and egress
// host_ports enforcement end-to-end through the egress proxy HTTP CONNECT tunnel.
func TestGitBroker_S16_LoopbackTCPViaEgressTunnel(t *testing.T) {
	ctx := context.Background()
	rootA := canonicalSecTempDir(t)
	rootB := canonicalSecTempDir(t)
	_, _ = setupSecGitRepo(t, rootA)
	_, repoB := setupSecGitRepo(t, rootB)

	auditStore, err := audit.Open(canonicalSecTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()

	sockDir, err := os.MkdirTemp("/tmp", "gb-sec16tcp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	b, err := gitbroker.New(sockDir, gitbroker.Options{Audit: auditStore, EnableLoopbackTCP: true})
	if err != nil {
		t.Fatalf("gitbroker.New(EnableLoopbackTCP): %v", err)
	}
	defer b.Close()

	epA, err := b.StartSession(ctx, gitbroker.SessionSpec{
		SessionID: "sec-s16tcp-a", ClientID: "client-a", ClientRoot: rootA, ContainerWorkDir: "/work",
	})
	if err != nil {
		t.Fatal(err)
	}
	epB, err := b.StartSession(ctx, gitbroker.SessionSpec{
		SessionID: "sec-s16tcp-b", ClientID: "client-b", ClientRoot: rootB, ContainerWorkDir: "/work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if epA.SocketPath != "" || epB.SocketPath != "" || epA.TCPPort <= 0 {
		t.Fatalf("unexpected endpoints: A=%+v B=%+v", epA, epB)
	}

	proxy := egress.NewProxy(egress.ProxyConfig{HostTarget: "127.0.0.1"})
	defer func() { _ = proxy.Close(ctx) }()

	pxA, err := proxy.SetClientWithHostPorts("client-a", []string{"example.com:443"}, []int{epA.TCPPort}, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("SetClientWithHostPorts(client-a): %v", err)
	}
	pxB, err := proxy.SetClientWithHostPorts("client-b", []string{"example.com:443"}, nil, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("SetClientWithHostPorts(client-b): %v", err)
	}

	tunnelPost := func(proxyAddr, sessID, tok, origin string, reqBody gitbroker.Request) (int, int, gitbroker.Response) {
		t.Helper()
		conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			t.Fatalf("dial proxy %s: %v", proxyAddr, err)
		}
		defer conn.Close()
		target := fmt.Sprintf("host.acf.internal:%d", epA.TCPPort)
		if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
			t.Fatalf("write CONNECT: %v", err)
		}
		br := bufio.NewReader(conn)
		cResp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatalf("read CONNECT response: %v", err)
		}
		_ = cResp.Body.Close()
		if cResp.StatusCode != http.StatusOK {
			return cResp.StatusCode, 0, gitbroker.Response{}
		}
		body, _ := json.Marshal(reqBody)
		hReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://broker/v1/sessions/"+sessID+"/exec", bytes.NewReader(body))
		if tok != "" {
			hReq.Header.Set("Authorization", "Bearer "+tok)
		}
		if origin != "" {
			hReq.Header.Set("Origin", origin)
		}
		hReq.Header.Set("Content-Type", "application/json")
		if err := hReq.Write(conn); err != nil {
			t.Fatalf("write broker HTTP req: %v", err)
		}
		resp, err := http.ReadResponse(br, hReq)
		if err != nil {
			t.Fatalf("read broker HTTP resp: %v", err)
		}
		defer resp.Body.Close()
		var out gitbroker.Response
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return cResp.StatusCode, resp.StatusCode, out
	}

	// Valid read inside Client A's root succeeds through CONNECT tunnel.
	if cCode, code, resp := tunnelPost(pxA.ListenAddr, epA.SessionID, epA.Token, "", gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
	}); cCode != http.StatusOK || code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("S-16 TCP valid ls-remote failed: connect=%d http=%d resp=%+v", cCode, code, resp)
	}
	// Cross-client repo escape fails with 403.
	if cCode, code, resp := tunnelPost(pxA.ListenAddr, epA.SessionID, epA.Token, "", gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", repoB}, Cwd: "/work/repo",
	}); cCode != http.StatusOK || code != http.StatusForbidden {
		t.Fatalf("S-16 TCP cross-client repo escape not refused: connect=%d http=%d resp=%+v", cCode, code, resp)
	}
	// Cross-session token fails with 401.
	if cCode, code, resp := tunnelPost(pxA.ListenAddr, epB.SessionID, epA.Token, "", gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
	}); cCode != http.StatusOK || code != http.StatusUnauthorized {
		t.Fatalf("S-16 TCP cross-session token not refused: connect=%d http=%d resp=%+v", cCode, code, resp)
	}
	// Unknown session ID fails with 401 and is audited.
	if cCode, code, resp := tunnelPost(pxA.ListenAddr, "unknown-sess", epA.Token, "", gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
	}); cCode != http.StatusOK || code != http.StatusUnauthorized {
		t.Fatalf("S-16 TCP unknown session not refused: connect=%d http=%d resp=%+v", cCode, code, resp)
	}
	// Foreign Origin header fails with 403 and is audited.
	if cCode, code, resp := tunnelPost(pxA.ListenAddr, epA.SessionID, epA.Token, "https://evil.test", gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
	}); cCode != http.StatusOK || code != http.StatusForbidden {
		t.Fatalf("S-16 TCP Origin header not refused: connect=%d http=%d resp=%+v", cCode, code, resp)
	}
	// Client B without the broker port allowlisted is refused by the egress proxy with 403.
	if cCode, _, _ := tunnelPost(pxB.ListenAddr, epB.SessionID, epB.Token, "", gitbroker.Request{
		Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
	}); cCode != http.StatusForbidden {
		t.Fatalf("S-16 TCP unlisted host_port on client-b not refused by egress proxy: connect=%d", cCode)
	}

	events, err := auditStore.Query(ctx, audit.Filter{Kind: audit.KindBrokerDecision, Limit: 50})
	if err != nil {
		t.Fatalf("auditStore.Query: %v", err)
	}
	var sawUnknown, sawOrigin bool
	for _, ev := range events {
		if ev.SessionID == "unknown-sess" && ev.Details["decision"] == "deny" {
			sawUnknown = true
		}
		if strings.Contains(ev.Summary, "origin") && ev.Details["decision"] == "deny" {
			sawOrigin = true
		}
	}
	if !sawUnknown || !sawOrigin {
		t.Fatalf("S-16 TCP missing audit denials: sawUnknown=%v sawOrigin=%v events=%+v", sawUnknown, sawOrigin, events)
	}
}
