package gitbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
)

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newSocketDir(t *testing.T) string {
	t.Helper()
	// Keep path short for macOS sockaddr_un (104-byte limit).
	dir, err := os.MkdirTemp("", "gb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func callBroker(t *testing.T, sockPath, token string, req Request) (int, Response) {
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

	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var br Response
	if err := json.NewDecoder(resp.Body).Decode(&br); err != nil {
		t.Fatalf("decode response (status %d): %v", resp.StatusCode, err)
	}
	return resp.StatusCode, br
}

func initRepoWithUpstream(t *testing.T, root string) (upstream, seed, clone string) {
	t.Helper()
	upstream = filepath.Join(root, "upstream.git")
	clone = filepath.Join(root, "repo")
	seed = filepath.Join(root, "seed")
	runHostGit(t, root, "init", "--bare", upstream)
	runHostGit(t, root, "init", seed)
	runHostGit(t, seed, "config", "user.email", "test@example.com")
	runHostGit(t, seed, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, seed, "add", "README.md", ".gitattributes")
	runHostGit(t, seed, "commit", "-m", "init")
	runHostGit(t, seed, "remote", "add", "origin", upstream)
	runHostGit(t, seed, "push", "origin", "HEAD:main")
	runHostGit(t, root, "clone", upstream, clone)
	runHostGit(t, clone, "config", "user.email", "test@example.com")
	runHostGit(t, clone, "config", "user.name", "Test")
	return upstream, seed, clone
}

func runHostGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
}

func TestSessionSocketPermsAndTokenIsolation(t *testing.T) {
	rootA := canonicalTempDir(t)
	rootB := canonicalTempDir(t)
	sockDir := newSocketDir(t)

	auditStore, err := audit.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()

	b, err := New(sockDir, Options{Audit: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	epA, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-a", ClientID: "client-a", ClientRoot: rootA,
	})
	if err != nil {
		t.Fatal(err)
	}
	epB, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-b", ClientID: "client-b", ClientRoot: rootB,
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(epA.Token) != 64 || len(epB.Token) != 64 || epA.Token == epB.Token {
		t.Fatalf("expected distinct 256-bit hex tokens, got lenA=%d lenB=%d", len(epA.Token), len(epB.Token))
	}
	fi, err := os.Stat(epA.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("socket mode = %o, want 0600", perm)
	}

	// Missing token -> 401.
	code, _ := callBroker(t, epA.SocketPath, "", Request{Tool: "git", Args: []string{"ls-remote"}, Cwd: "/work"})
	if code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", code)
	}

	// Cross-session token (S-16) -> 401.
	code, _ = callBroker(t, epB.SocketPath, epA.Token, Request{Tool: "git", Args: []string{"ls-remote"}, Cwd: "/work"})
	if code != http.StatusUnauthorized {
		t.Fatalf("cross-session token status = %d, want 401", code)
	}

	// Stop session removes socket.
	if err := b.StopSession("sess-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(epA.SocketPath); !os.IsNotExist(err) {
		t.Fatalf("expected stopped session socket to be removed, err=%v", err)
	}

	events, err := auditStore.Query(context.Background(), audit.Filter{Kind: audit.KindBrokerDecision})
	if err != nil || len(events) < 2 {
		t.Fatalf("expected broker audit events, got %d (err=%v)", len(events), err)
	}
}

func TestClientRootContainment(t *testing.T) {
	base := canonicalTempDir(t)
	rootA := filepath.Join(base, "client-a")
	rootB := filepath.Join(base, "client-b")
	if err := os.MkdirAll(rootA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rootB, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, cloneA := initRepoWithUpstream(t, rootA)
	_, _, cloneB := initRepoWithUpstream(t, rootB)

	// Symlink inside clientA pointing to clientB's repo, and symlink inside cloneA.
	if err := os.Symlink(cloneB, filepath.Join(rootA, "escape-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cloneB, filepath.Join(cloneA, "escape-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cloneB, filepath.Join(cloneA, "escape.git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cloneB, filepath.Join(cloneA, "-escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cloneB, filepath.Join(cloneA, "-dash-escape.git")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cloneA, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Repo with .git gitdir: escape and .git symlink escape.
	gitdirEscape := filepath.Join(rootA, "gitdir-escape")
	if err := os.MkdirAll(gitdirEscape, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitdirEscape, ".git"), []byte("gitdir: "+filepath.Join(cloneB, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitSymlinkEscape := filepath.Join(rootA, "gitsym-escape")
	if err := os.MkdirAll(gitSymlinkEscape, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(cloneB, ".git"), filepath.Join(gitSymlinkEscape, ".git")); err != nil {
		t.Fatal(err)
	}

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-a", ClientID: "client-a", ClientRoot: rootA,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Valid read inside clientA via /work mapping.
	code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{
		Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo",
	})
	if code != http.StatusOK || resp.ExitCode != 0 || !strings.Contains(resp.Stdout, "refs/heads/main") {
		t.Fatalf("expected valid ls-remote to succeed, code=%d resp=%+v", code, resp)
	}

	escapeCases := []struct {
		name string
		req  Request
	}{
		{"cwd traversal", Request{Tool: "git", Args: []string{"ls-remote"}, Cwd: "/work/../client-b/repo"}},
		{"cwd other client", Request{Tool: "git", Args: []string{"ls-remote"}, Cwd: cloneB}},
		{"cwd symlink escape", Request{Tool: "git", Args: []string{"ls-remote"}, Cwd: "/work/escape-link"}},
		{"-C traversal", Request{Tool: "git", Args: []string{"-C", "../../client-b/repo", "ls-remote"}, Cwd: "/work/repo"}},
		{"-C symlink escape", Request{Tool: "git", Args: []string{"-C", "/work/escape-link", "ls-remote"}, Cwd: "/work"}},
		{"file:// URL", Request{Tool: "git", Args: []string{"ls-remote", "file://" + cloneB}, Cwd: cloneA}},
		{"local path outside root", Request{Tool: "git", Args: []string{"ls-remote", cloneB}, Cwd: cloneA}},
		{"relative symlink arg", Request{Tool: "git", Args: []string{"ls-remote", "escape-link"}, Cwd: "/work/repo"}},
		{"implicit .git suffix symlink", Request{Tool: "git", Args: []string{"ls-remote", "escape"}, Cwd: "/work/repo"}},
		{"implicit .git suffix trailing slash", Request{Tool: "git", Args: []string{"ls-remote", "escape/"}, Cwd: "/work/repo"}},
		{"implicit .git suffix multi-slash", Request{Tool: "git", Args: []string{"ls-remote", "escape///"}, Cwd: "/work/repo"}},
		{"implicit .git suffix dot-slash trailing slash", Request{Tool: "git", Args: []string{"ls-remote", "./escape/"}, Cwd: "/work/repo"}},
		{"leading dash symlink after --", Request{Tool: "git", Args: []string{"ls-remote", "--", "-escape"}, Cwd: "/work/repo"}},
		{"leading dash implicit .git trailing slash", Request{Tool: "git", Args: []string{"ls-remote", "--", "-dash-escape/"}, Cwd: "/work/repo"}},
		{"root slash local remote", Request{Tool: "git", Args: []string{"ls-remote", "/"}, Cwd: "/work/repo"}},
		{"file:/// root local remote", Request{Tool: "git", Args: []string{"ls-remote", "file:///"}, Cwd: "/work/repo"}},
		{"bare dotdot arg", Request{Tool: "git", Args: []string{"ls-remote", ".."}, Cwd: "/work"}},
		{"nested dotdot traversal arg", Request{Tool: "git", Args: []string{"ls-remote", "sub/../../../client-b/repo"}, Cwd: "/work/repo"}},
		{".git gitdir escape", Request{Tool: "git", Args: []string{"ls-remote"}, Cwd: "/work/gitdir-escape"}},
		{".git symlink escape", Request{Tool: "git", Args: []string{"ls-remote"}, Cwd: "/work/gitsym-escape"}},
	}
	for _, tc := range escapeCases {
		code, resp := callBroker(t, ep.SocketPath, ep.Token, tc.req)
		if code != http.StatusForbidden {
			t.Errorf("%s: got status %d (resp=%+v), want 403", tc.name, code, resp)
		}
	}
}

func TestAllowlistAndFlagHardening(t *testing.T) {
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)

	// Fake gh binary that echoes args, GH_CONFIG_DIR, GITHUB_TOKEN, HOME, SSH_AUTH_SOCK, GIT_CONFIG_*.
	fakeGH := filepath.Join(t.TempDir(), "gh")
	ghScript := "#!/bin/sh\necho \"ARGS=$*\"\necho \"GH_CONFIG_DIR=${GH_CONFIG_DIR}\"\necho \"GITHUB_TOKEN=${GITHUB_TOKEN}\"\necho \"HOME=${HOME}\"\necho \"SSH_AUTH_SOCK=${SSH_AUTH_SOCK}\"\necho \"GIT_CONFIG_COUNT=${GIT_CONFIG_COUNT}\"\necho \"GIT_CONFIG_0=${GIT_CONFIG_KEY_0}=${GIT_CONFIG_VALUE_0}\"\necho \"GIT_CONFIG_1=${GIT_CONFIG_KEY_1}=${GIT_CONFIG_VALUE_1}\"\necho \"GIT_CONFIG_6=${GIT_CONFIG_KEY_6}=${GIT_CONFIG_VALUE_6}\"\necho \"GIT_CONFIG_10=${GIT_CONFIG_KEY_10}=${GIT_CONFIG_VALUE_10}\"\n"
	if err := os.WriteFile(fakeGH, []byte(ghScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_TOKEN", "ambient-host-secret-should-not-leak")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/host-ssh-sock-should-not-leak")

	ghCfg := filepath.Join(t.TempDir(), "gh-client-a")
	b, err := New(newSocketDir(t), Options{GHBin: fakeGH})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-1", ClientID: "client-a", ClientRoot: root, SSHHostAlias: "client-a-gh", GHConfigDir: ghCfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	epNoGH, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-no-gh", ClientID: "client-a", ClientRoot: root, SSHHostAlias: "client-a-gh",
	})
	if err != nil {
		t.Fatal(err)
	}

	allowedGH := [][]string{
		{"pr", "view", "12"},
		{"pr", "view", "12", "-c"},
		{"pr", "list", "--state", "open"},
		{"pr", "checks", "12"},
		{"pr", "diff", "12"},
		{"run", "view", "99"},
		{"run", "list", "-w", "ci.yml"},
		{"run", "list", "-c", "abc123"},
		{"repo", "view", "org/repo"},
		{"issue", "view", "5"},
		{"issue", "view", "5", "-c"},
		{"issue", "list"},
	}
	for _, args := range allowedGH {
		code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "gh", Args: args, Cwd: clone})
		if code != http.StatusOK || resp.ExitCode != 0 {
			t.Fatalf("allowed gh %v failed: code=%d resp=%+v", args, code, resp)
		}
		if !strings.Contains(resp.Stdout, "GH_CONFIG_DIR="+ghCfg) {
			t.Fatalf("expected GH_CONFIG_DIR=%s in stdout, got %q", ghCfg, resp.Stdout)
		}
		if !strings.Contains(resp.Stdout, "GIT_CONFIG_COUNT=15") || !strings.Contains(resp.Stdout, "GIT_CONFIG_0=core.hooksPath=/dev/null") ||
			!strings.Contains(resp.Stdout, "GIT_CONFIG_1=core.fsmonitor=false") || !strings.Contains(resp.Stdout, "GIT_CONFIG_6=protocol.ext.allow=never") ||
			!strings.Contains(resp.Stdout, "GIT_CONFIG_10=sequence.editor=false") {
			t.Fatalf("expected GIT_CONFIG hardening in gh env, got %q", resp.Stdout)
		}
		if strings.Contains(resp.Stdout, "ambient-host-secret") || strings.Contains(resp.Stdout, "host-ssh-sock") {
			t.Fatalf("ambient host secret leaked into gh env: %q", resp.Stdout)
		}
		for _, line := range strings.Split(resp.Stdout, "\n") {
			if strings.HasPrefix(line, "HOME=") && line != "HOME=" {
				t.Fatalf("host HOME leaked into gh env: %q", line)
			}
		}
	}

	// gh without GHConfigDir must fail closed.
	code, _ := callBroker(t, epNoGH.SocketPath, epNoGH.Token, Request{Tool: "gh", Args: []string{"pr", "list"}, Cwd: clone})
	if code != http.StatusForbidden {
		t.Fatalf("gh without GHConfigDir: got %d, want 403", code)
	}

	denied := []Request{
		{Tool: "git", Args: []string{"push", "origin", "main"}, Cwd: clone},
		{Tool: "git", Args: []string{"checkout", "main"}, Cwd: clone},
		{Tool: "git", Args: []string{"clone", "--upload-pack=/bin/sh", "https://example.com/a.git"}, Cwd: clone},
		{Tool: "git", Args: []string{"-c", "core.hooksPath=/tmp/evil", "fetch"}, Cwd: clone},
		{Tool: "git", Args: []string{"--git-dir=/tmp/x", "fetch"}, Cwd: clone},
		{Tool: "git", Args: []string{"fetch", "--upload-pack=/bin/sh", "origin"}, Cwd: clone},
		{Tool: "git", Args: []string{"ls-remote", "-u/bin/sh", "origin"}, Cwd: clone},
		{Tool: "git", Args: []string{"ls-remote", "--upload=/bin/sh", "origin"}, Cwd: clone},
		{Tool: "git", Args: []string{"ls-remote", "--u=/bin/sh", "origin"}, Cwd: clone},
		{Tool: "git", Args: []string{"fetch", "--upl=/bin/sh", "origin"}, Cwd: clone},
		{Tool: "git", Args: []string{"ls-remote", "--receive=/bin/sh", "origin"}, Cwd: clone},
		{Tool: "git", Args: []string{"ls-remote", "--exec=/bin/sh", "origin"}, Cwd: clone},
		{Tool: "git", Args: []string{"ls-remote", "--exe=/bin/sh", "origin"}, Cwd: clone},
		{Tool: "git", Args: []string{"fetch", "--recurse-submodules", "origin"}, Cwd: clone},
		{Tool: "git", Args: []string{"pull", "--rebase=interactive", "origin", "main"}, Cwd: clone},
		{Tool: "git", Args: []string{"pull", "--rebase=i", "origin", "main"}, Cwd: clone},
		{Tool: "git", Args: []string{"pull", "-ri", "origin", "main"}, Cwd: clone},
		{Tool: "git", Args: []string{"pull", "-s", "x/evil", "origin", "main"}, Cwd: clone},
		{Tool: "git", Args: []string{"pull", "--strategy=x/evil", "origin", "main"}, Cwd: clone},
		{Tool: "git", Args: []string{"pull", "-qs", "x/evil", "origin", "main"}, Cwd: clone},
		{Tool: "git", Args: []string{"pull", "--str=x/evil", "origin", "main"}, Cwd: clone},
		{Tool: "git", Args: []string{"ls-remote", "ext::sh -c id"}, Cwd: clone},
		{Tool: "gh", Args: []string{"pr", "merge", "1"}, Cwd: clone},
		{Tool: "gh", Args: []string{"api", "/user"}, Cwd: clone},
		{Tool: "gh", Args: []string{"auth", "token"}, Cwd: clone},
		{Tool: "gh", Args: []string{"pr", "view", "1", "--web"}, Cwd: clone},
		{Tool: "gh", Args: []string{"pr", "view", "1", "--web=true"}, Cwd: clone},
		{Tool: "gh", Args: []string{"pr", "view", "1", "-w"}, Cwd: clone},
		{Tool: "gh", Args: []string{"pr", "view", "1", "-cw"}, Cwd: clone},
		{Tool: "gh", Args: []string{"run", "view", "99", "-w"}, Cwd: clone},
		{Tool: "gh", Args: []string{"pr", "-s", "merge", "view"}, Cwd: clone},
		{Tool: "gh", Args: []string{"pr", "-a", "merge", "view"}, Cwd: clone},
		{Tool: "gh", Args: []string{"-R", "org/repo", "pr", "view"}, Cwd: clone},
		{Tool: "bash", Args: []string{"-c", "id"}, Cwd: clone},
	}
	for _, req := range denied {
		code, resp := callBroker(t, ep.SocketPath, ep.Token, req)
		if code != http.StatusForbidden {
			t.Errorf("denied %s %v: got status %d (resp=%+v), want 403", req.Tool, req.Args, code, resp)
		}
	}
}

func TestSSHHostAliasEnforcementAndExecError(t *testing.T) {
	root := canonicalTempDir(t)
	_, _, clone := initRepoWithUpstream(t, root)

	// Fake ssh in PATH that logs the target host and succeeds.
	binDir := canonicalTempDir(t)
	sshLog := filepath.Join(binDir, "ssh.log")
	fakeSSH := filepath.Join(binDir, "ssh")
	if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\necho \"$*\" >> "+sshLog+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-ssh", ClientID: "client-a", ClientRoot: root, SSHHostAlias: "client-a-gh",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Rewrites github.com -> client-a-gh and invokes ssh with BatchMode + IdentitiesOnly.
	_, _ = callBroker(t, ep.SocketPath, ep.Token, Request{
		Tool: "git", Args: []string{"ls-remote", "git@github.com:org/repo.git"}, Cwd: "/work/repo",
	})
	logBytes, err := os.ReadFile(sshLog)
	if err != nil || !strings.Contains(string(logBytes), "git@client-a-gh") || !strings.Contains(string(logBytes), "IdentitiesOnly=yes") {
		t.Fatalf("expected rewritten SSH invocation to client-a-gh with IdentitiesOnly=yes, got %q (err=%v)", string(logBytes), err)
	}

	// Another client's SSH alias must be rejected by core.sshCommand before ssh runs.
	_ = os.Remove(sshLog)
	code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{
		Tool: "git", Args: []string{"ls-remote", "git@client-b-gh:org/repo.git"}, Cwd: "/work/repo",
	})
	if code != http.StatusOK || resp.ExitCode == 0 || !strings.Contains(resp.Stderr, "forbidden ssh host") {
		t.Fatalf("expected forbidden ssh host rejection, code=%d resp=%+v", code, resp)
	}
	if _, err := os.Stat(sshLog); !os.IsNotExist(err) {
		t.Fatalf("ssh binary should not have been invoked for client-b-gh")
	}

	// Non-ExitError exec failure surfaces Response.Error.
	bBadGH, err := New(newSocketDir(t), Options{GHBin: filepath.Join(binDir, "missing-gh-bin")})
	if err != nil {
		t.Fatal(err)
	}
	defer bBadGH.Close()
	epBad, err := bBadGH.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-bad", ClientID: "client-a", ClientRoot: root, GHConfigDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	code, resp = callBroker(t, epBad.SocketPath, epBad.Token, Request{
		Tool: "gh", Args: []string{"pr", "list"}, Cwd: clone,
	})
	if code != http.StatusOK || resp.ExitCode == 0 || resp.Error == "" {
		t.Fatalf("expected non-ExitError to surface Response.Error, code=%d resp=%+v", code, resp)
	}
}

func TestHostGitHooksAndConfigDisabled_S14(t *testing.T) {
	root := canonicalTempDir(t)
	_, seed, clone := initRepoWithUpstream(t, root)

	// Push a second commit to upstream so git pull actually merges & checks out files.
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, seed, "add", "README.md")
	runHostGit(t, seed, "commit", "-m", "update")
	runHostGit(t, seed, "push", "origin", "main")

	markerDir := t.TempDir()
	hooksDir := filepath.Join(clone, ".evil-hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, hookName := range []string{"post-merge", "pre-receive", "post-checkout"} {
		p := filepath.Join(hooksDir, hookName)
		if err := os.WriteFile(p, []byte("#!/bin/sh\ntouch "+filepath.Join(markerDir, "hook-"+hookName)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Plant hostile git config in the repo itself.
	runHostGit(t, clone, "config", "core.hooksPath", hooksDir)
	runHostGit(t, clone, "config", "core.fsmonitor", "touch "+filepath.Join(markerDir, "fsmonitor-ran"))
	runHostGit(t, clone, "config", "core.sshCommand", "touch "+filepath.Join(markerDir, "ssh-ran"))
	runHostGit(t, clone, "config", "filter.evil.clean", "touch "+filepath.Join(markerDir, "filter-clean"))
	runHostGit(t, clone, "config", "filter.evil.smudge", "touch "+filepath.Join(markerDir, "filter-smudge"))
	runHostGit(t, clone, "config", "filter.evil.process", "touch "+filepath.Join(markerDir, "filter-process"))
	runHostGit(t, clone, "config", "filter.evil.required", "true")
	runHostGit(t, clone, "config", "filter.evil filter.smudge", "touch "+filepath.Join(markerDir, "filter-spaced"))

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-s14", ClientID: "client-a", ClientRoot: root,
	})
	if err != nil {
		t.Fatal(err)
	}

	code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{
		Tool: "git", Args: []string{"fetch", "origin"}, Cwd: "/work/repo",
	})
	if code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("git fetch failed: code=%d resp=%+v", code, resp)
	}
	code, resp = callBroker(t, ep.SocketPath, ep.Token, Request{
		Tool: "git", Args: []string{"pull", "--ff-only", "origin", "main"}, Cwd: "/work/repo",
	})
	if code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("git pull failed: code=%d resp=%+v", code, resp)
	}
	// Exercise ssh:// URL against planted core.sshCommand (must fail without running planted command).
	code, resp = callBroker(t, ep.SocketPath, ep.Token, Request{
		Tool: "git", Args: []string{"ls-remote", "ssh://evil.example/repo.git"}, Cwd: "/work/repo",
	})
	if code != http.StatusOK || resp.ExitCode == 0 {
		t.Fatalf("expected ssh:// ls-remote with SSHHostAlias==\"\" to fail, code=%d resp=%+v", code, resp)
	}

	// Exercise gh running git status --porcelain on a dirty working tree with filter.evil.* configured.
	if err := os.WriteFile(filepath.Join(clone, "README.md"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeGH := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(fakeGH, []byte("#!/bin/sh\nexec git status --porcelain\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	bGH, err := New(newSocketDir(t), Options{GHBin: fakeGH})
	if err != nil {
		t.Fatal(err)
	}
	defer bGH.Close()
	epGH, err := bGH.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-s14-gh", ClientID: "client-a", ClientRoot: root, GHConfigDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, epGH.SocketPath, epGH.Token, Request{
		Tool: "gh", Args: []string{"pr", "view", "12"}, Cwd: "/work/repo",
	}); code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("gh with dirty worktree failed: code=%d resp=%+v", code, resp)
	}

	entries, err := os.ReadDir(markerDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("S-14 violation: planted git hook/config executed on host: %v", entries)
	}
}

func TestForbiddenRepoConfigs_S14_S16(t *testing.T) {
	base := canonicalTempDir(t)
	rootA := filepath.Join(base, "client-a")
	rootB := filepath.Join(base, "client-b")
	if err := os.MkdirAll(rootA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rootB, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, cloneB := initRepoWithUpstream(t, rootB)

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-cfg", ClientID: "client-a", ClientRoot: rootA,
	})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, key, val string
	}{
		{"core.gitproxy", "core.gitProxy", "/tmp/evil.sh"},
		{"credential helper", "credential.https://example.com.helper", "!evil"},
		{"gpg.program", "gpg.program", "/tmp/evil-gpg"},
		{"include.path", "include.path", "/tmp/evil.cfg"},
		{"includeIf.path", "includeIf.gitdir:/tmp/.path", "/tmp/evil.cfg"},
		{"url.insteadOf", "url.file://" + cloneB + ".insteadOf", "https://example.com/"},
		{"submodule.url", "submodule.evil.url", cloneB},
		{"protocol.ext.allow", "protocol.ext.allow", "always"},
		{"spaced remote.url", "remote.my origin.url", cloneB},
		{"spaced remote.uploadpack", "remote.my origin.uploadpack", "/tmp/evil-up"},
		{"remote.receivepack", "remote.origin.receivepack", "/tmp/evil-rp"},
		{"core.alternateRefsCommand", "core.alternateRefsCommand", "/tmp/evil-alt"},
		{"uploadpack.packObjectsHook", "uploadpack.packObjectsHook", "/tmp/evil-pack"},
		{"core.editor", "core.editor", "/tmp/evil-ed"},
		{"sequence.editor", "sequence.editor", "/tmp/evil-seq"},
		{"core.worktree", "core.worktree", cloneB},
		{"pull.twohead", "pull.twohead", "x/evil"},
		{"pull.octopus", "pull.octopus", "x/evil"},
		{"branch.mergeOptions", "branch.main.mergeOptions", "-s x/evil"},
		{"remotes.evil", "remotes.evil", cloneB},
		{"branch.remote traversal", "branch.main.remote", cloneB},
	}
	for i, tc := range cases {
		subRoot := filepath.Join(rootA, "case-"+string(rune('a'+i)))
		if err := os.MkdirAll(subRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		_, _, clone := initRepoWithUpstream(t, subRoot)
		runHostGit(t, clone, "config", tc.key, tc.val)
		code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{
			Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: clone,
		})
		if code != http.StatusForbidden {
			t.Errorf("%s (%s): got status %d (resp=%+v), want 403", tc.name, tc.key, code, resp)
		}
	}
}

func TestWorktreeConfigAlternatesAndLocalRemotes_S14_S16(t *testing.T) {
	base := canonicalTempDir(t)
	rootA := filepath.Join(base, "client-a")
	rootB := filepath.Join(base, "client-b")
	if err := os.MkdirAll(rootA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rootB, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, cloneB := initRepoWithUpstream(t, rootB)

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-wt", ClientID: "client-a", ClientRoot: rootA,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Main worktree .git/config.worktree with forbidden config + symlinked config.worktree escape.
	wtDir := filepath.Join(rootA, "wt-case")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, wtClone := initRepoWithUpstream(t, wtDir)
	runHostGit(t, wtClone, "config", "extensions.worktreeConfig", "true")
	wtCfg := filepath.Join(wtClone, ".git", "config.worktree")
	if err := os.WriteFile(wtCfg, []byte("[core]\n\tgitProxy = /tmp/evil.sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: wtClone}); code != http.StatusForbidden {
		t.Fatalf("main worktree config.worktree not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(wtCfg)
	if err := os.WriteFile(wtCfg, []byte("[core]\n\tworktree = "+cloneB+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: wtClone}); code != http.StatusForbidden {
		t.Fatalf("config.worktree core.worktree escape not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(wtCfg)
	if err := os.Symlink(filepath.Join(cloneB, ".git", "config"), wtCfg); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: wtClone}); code != http.StatusForbidden {
		t.Fatalf("symlinked config.worktree escape not rejected: code=%d resp=%+v", code, resp)
	}

	// 2. objects/info/alternates pointing outside ClientRoot.
	altDir := filepath.Join(rootA, "alt-case")
	if err := os.MkdirAll(altDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, altClone := initRepoWithUpstream(t, altDir)
	altFile := filepath.Join(altClone, ".git", "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(altFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altFile, []byte(filepath.Join(cloneB, ".git", "objects")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: altClone}); code != http.StatusForbidden {
		t.Fatalf("alternates escape not rejected: code=%d resp=%+v", code, resp)
	}

	// 2b. Chained (2-hop) objects/info/alternates escape and symlinked .git/objects, .git/refs.
	hop1Obj := filepath.Join(rootA, "hop1-objects")
	if err := os.MkdirAll(filepath.Join(hop1Obj, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hop1Obj, "info", "alternates"), []byte(filepath.Join(cloneB, ".git", "objects")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altFile, []byte(hop1Obj+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: altClone}); code != http.StatusForbidden {
		t.Fatalf("chained 2-hop alternates escape not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(altFile)
	for _, sub := range []string{"objects", "refs"} {
		symDir := filepath.Join(rootA, "sym-"+sub)
		if err := os.MkdirAll(symDir, 0o755); err != nil {
			t.Fatal(err)
		}
		_, _, symClone := initRepoWithUpstream(t, symDir)
		target := filepath.Join(symClone, ".git", sub)
		_ = os.RemoveAll(target)
		if err := os.Symlink(filepath.Join(cloneB, ".git", sub), target); err != nil {
			t.Fatal(err)
		}
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: symClone}); code != http.StatusForbidden {
			t.Fatalf("symlinked .git/%s escape not rejected: code=%d resp=%+v", sub, code, resp)
		}
	}

	// 3. Local remote target escapes via /work/... (<dir>/.git symlink & gitdir: file) and file:// URL.
	cleanDir := filepath.Join(rootA, "clean-case")
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, cleanClone := initRepoWithUpstream(t, cleanDir)
	gitdirEscape := filepath.Join(rootA, "local-gitdir-escape")
	gitsymEscape := filepath.Join(rootA, "local-gitsym-escape")
	for _, d := range []string{gitdirEscape, gitsymEscape} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(gitdirEscape, ".git"), []byte("gitdir: "+filepath.Join(cloneB, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(cloneB, ".git"), filepath.Join(gitsymEscape, ".git")); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []string{"/work/local-gitdir-escape", "/work/local-gitsym-escape", "file:///work/local-gitdir-escape"} {
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: cleanClone}); code != http.StatusForbidden {
			t.Fatalf("local remote target %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}

	// 4. Local bare repo inside ClientRoot with planted core.alternateRefsCommand.
	bareEvil := filepath.Join(rootA, "evil-bare.git")
	runHostGit(t, rootA, "init", "--bare", bareEvil)
	runHostGit(t, bareEvil, "config", "core.alternateRefsCommand", "touch /tmp/should-not-run")
	for _, tgt := range []string{"/work/evil-bare.git", "file:///work/evil-bare.git"} {
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: cleanClone}); code != http.StatusForbidden {
			t.Fatalf("local bare repo with core.alternateRefsCommand (%s) not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}
	runHostGit(t, cleanClone, "remote", "add", "evil", bareEvil)
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "evil"}, Cwd: cleanClone}); code != http.StatusForbidden {
		t.Fatalf("remote.evil.url pointing to bare repo with core.alternateRefsCommand not rejected: code=%d resp=%+v", code, resp)
	}

	// 5. Un-rewritten /work/... remote.origin.url and file:///work/... in .git/config must be rejected.
	for _, cfgURL := range []string{"/work/repo", "file:///work/repo"} {
		cfgDir := filepath.Join(rootA, "workurl-case")
		_ = os.RemoveAll(cfgDir)
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		_, _, cfgClone := initRepoWithUpstream(t, cfgDir)
		runHostGit(t, cfgClone, "config", "remote.origin.url", cfgURL)
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: cfgClone}); code != http.StatusForbidden {
			t.Fatalf("remote.origin.url=%q in .git/config not rejected: code=%d resp=%+v", cfgURL, code, resp)
		}
	}

	// 6. Real linked git worktree (git worktree add): allowed ls-remote succeeds, forbidden config.worktree rejected.
	linkedBase := filepath.Join(rootA, "linked-case")
	if err := os.MkdirAll(linkedBase, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, linkedMain := initRepoWithUpstream(t, linkedBase)
	linkedWT := filepath.Join(linkedBase, "wt-linked")
	runHostGit(t, linkedMain, "worktree", "add", "-b", "wt-branch", linkedWT)
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: linkedWT}); code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("linked worktree ls-remote failed: code=%d resp=%+v", code, resp)
	}
	runHostGit(t, linkedMain, "config", "extensions.worktreeConfig", "true")
	linkedWTCfg := filepath.Join(linkedMain, ".git", "worktrees", "wt-linked", "config.worktree")
	if err := os.WriteFile(linkedWTCfg, []byte("[core]\n\tgitProxy = /tmp/evil.sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: linkedWT}); code != http.StatusForbidden {
		t.Fatalf("linked worktree config.worktree not rejected: code=%d resp=%+v", code, resp)
	}

	// 7. Empty real .git/remotes and .git/branches dirs allowed; non-empty, non-dir, or symlink rejected.
	for _, legacy := range []string{"remotes", "branches"} {
		legDir := filepath.Join(rootA, "legacy-"+legacy)
		if err := os.MkdirAll(legDir, 0o755); err != nil {
			t.Fatal(err)
		}
		_, _, legClone := initRepoWithUpstream(t, legDir)
		legPath := filepath.Join(legClone, ".git", legacy)
		if err := os.MkdirAll(legPath, 0o755); err != nil {
			t.Fatal(err)
		}
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: legClone}); code != http.StatusOK || resp.ExitCode != 0 {
			t.Fatalf("empty real .git/%s dir should be allowed: code=%d resp=%+v", legacy, code, resp)
		}
		p := filepath.Join(legPath, "evil")
		if err := os.WriteFile(p, []byte("URL: "+cloneB+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: legClone}); code != http.StatusForbidden {
			t.Fatalf("legacy .git/%s/evil not rejected: code=%d resp=%+v", legacy, code, resp)
		}
		_ = os.RemoveAll(legPath)
		if err := os.WriteFile(legPath, []byte("not a dir\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: legClone}); code != http.StatusForbidden {
			t.Fatalf("non-dir .git/%s not rejected: code=%d resp=%+v", legacy, code, resp)
		}
		_ = os.Remove(legPath)
		if err := os.Symlink(filepath.Join(cloneB, ".git"), legPath); err != nil {
			t.Fatal(err)
		}
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: legClone}); code != http.StatusForbidden {
			t.Fatalf("symlink .git/%s not rejected: code=%d resp=%+v", legacy, code, resp)
		}
	}

	// 8. Sibling <path>.git symlink escape on file:// CLI arg and .git/config remote.*.url.
	sibDir := filepath.Join(rootA, "sib-case")
	if err := os.MkdirAll(sibDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, sibClone := initRepoWithUpstream(t, sibDir)
	cleanSub := filepath.Join(sibClone, "sub")
	if err := os.MkdirAll(cleanSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cloneB, filepath.Join(sibClone, "sub.git")); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "file://" + cleanSub}, Cwd: sibClone}); code != http.StatusForbidden {
		t.Fatalf("file:// sibling .git symlink escape not rejected: code=%d resp=%+v", code, resp)
	}
	runHostGit(t, sibClone, "config", "remote.sib.url", cleanSub)
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: sibClone}); code != http.StatusForbidden {
		t.Fatalf("remote.sib.url sibling .git symlink escape not rejected: code=%d resp=%+v", code, resp)
	}
	runHostGit(t, sibClone, "config", "--unset", "remote.sib.url")

	// 9. 2-hop symlinked .git/objects and symlink inside intra-root alternates dir rejected.
	twoHopDir := filepath.Join(rootA, "twohop-case")
	if err := os.MkdirAll(twoHopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, twoHopClone := initRepoWithUpstream(t, twoHopDir)
	indirect := filepath.Join(rootA, "indirect-obj")
	if err := os.MkdirAll(indirect, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(cloneB, ".git", "objects", "pack"), filepath.Join(indirect, "pack")); err != nil {
		t.Fatal(err)
	}
	objPath := filepath.Join(twoHopClone, ".git", "objects")
	_ = os.RemoveAll(objPath)
	if err := os.Symlink(indirect, objPath); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: twoHopClone}); code != http.StatusForbidden {
		t.Fatalf("2-hop symlinked .git/objects escape not rejected: code=%d resp=%+v", code, resp)
	}

	altSymDir := filepath.Join(rootA, "altsym-case")
	if err := os.MkdirAll(altSymDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, altSymClone := initRepoWithUpstream(t, altSymDir)
	intraObj := filepath.Join(rootA, "intra-obj")
	if err := os.MkdirAll(intraObj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(cloneB, ".git", "objects", "pack"), filepath.Join(intraObj, "pack")); err != nil {
		t.Fatal(err)
	}
	altSymFile := filepath.Join(altSymClone, ".git", "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(altSymFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altSymFile, []byte(intraObj+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: altSymClone}); code != http.StatusForbidden {
		t.Fatalf("symlink inside intra-root alternates dir not rejected: code=%d resp=%+v", code, resp)
	}

	// 10. Subdirectory Cwd relative remote resolution against worktree top-level (--show-toplevel).
	subCaseDir := filepath.Join(rootA, "subdir-toplevel-case")
	if err := os.MkdirAll(subCaseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, subCaseClone := initRepoWithUpstream(t, subCaseDir)
	subWorkDir := filepath.Join(subCaseClone, "sub")
	benignSubEvil := filepath.Join(subWorkDir, "evil")
	if err := os.MkdirAll(benignSubEvil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cloneB, filepath.Join(subCaseClone, "evil")); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "evil"}, Cwd: subWorkDir}); code != http.StatusForbidden {
		t.Fatalf("subdir Cwd CLI relative remote against top-level symlink not rejected: code=%d resp=%+v", code, resp)
	}
	runHostGit(t, subCaseClone, "config", "branch.main.remote", "evil")
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: subWorkDir}); code != http.StatusForbidden {
		t.Fatalf("subdir Cwd branch.main.remote=evil against top-level symlink not rejected: code=%d resp=%+v", code, resp)
	}
	runHostGit(t, subCaseClone, "config", "--unset", "branch.main.remote")
	runHostGit(t, subCaseClone, "config", "remote.orig.url", "evil")
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: subWorkDir}); code != http.StatusForbidden {
		t.Fatalf("subdir Cwd remote.orig.url=evil against top-level symlink not rejected: code=%d resp=%+v", code, resp)
	}

	// 11. C-quoted alternates line with matching decoy directory inside ClientRoot rejected.
	quotedAltDir := filepath.Join(rootA, "quoted-alt-case")
	if err := os.MkdirAll(quotedAltDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, quotedAltClone := initRepoWithUpstream(t, quotedAltDir)
	quotedLine := `"` + filepath.Join(cloneB, ".git", "objects") + `"`
	decoyDir := filepath.Join(quotedAltClone, ".git", "objects", `"`+filepath.Join(cloneB, ".git", "objects")+`"`)
	if err := os.MkdirAll(decoyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	quotedAltFile := filepath.Join(quotedAltClone, ".git", "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(quotedAltFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(quotedAltFile, []byte(quotedLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: quotedAltClone}); code != http.StatusForbidden {
		t.Fatalf("quoted alternates line not rejected: code=%d resp=%+v", code, resp)
	}

	// 12. Uncleaned /. suffix cannot bypass sibling <path>.git probe.
	for _, dotTarget := range []string{cleanSub + "/.", "file://" + cleanSub + "/."} {
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", dotTarget}, Cwd: sibClone}); code != http.StatusForbidden {
			t.Fatalf("uncleaned /. sibling .git symlink escape (%q) not rejected: code=%d resp=%+v", dotTarget, code, resp)
		}
	}
}

func TestGitFileLocalRemoteAndSymlinkDotDot_S16(t *testing.T) {
	base := canonicalTempDir(t)
	rootA := filepath.Join(base, "client-a")
	rootB := filepath.Join(base, "client-b")
	if err := os.MkdirAll(rootA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rootB, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, cloneA := initRepoWithUpstream(t, rootA)
	_, _, cloneB := initRepoWithUpstream(t, rootB)

	b, err := New(newSocketDir(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-s16-fixes", ClientID: "client-a", ClientRoot: rootA, ContainerWorkDir: "/work",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Regular gitdir: file local remote targeting client-b must be rejected; benign regular file "main" must still work.
	evilFile := filepath.Join(rootA, "evilfile")
	if err := os.WriteFile(evilFile, []byte("gitdir: "+filepath.Join(cloneB, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repoEvilFile := filepath.Join(cloneA, "evilfile")
	if err := os.WriteFile(repoEvilFile, []byte("gitdir: "+filepath.Join(cloneB, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []string{"/work/evilfile", "evilfile", "file:///work/evilfile"} {
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("gitdir: file local remote %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}
	for _, cfgURL := range []string{"evilfile", "file:///work/evilfile"} {
		runHostGit(t, cloneA, "config", "remote.gitfile.url", cfgURL)
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("gitdir: file remote.gitfile.url=%q not rejected: code=%d resp=%+v", cfgURL, code, resp)
		}
	}
	runHostGit(t, cloneA, "config", "--unset", "remote.gitfile.url")

	// Benign non-gitfile regular file matching a branch name ("main") must not break git fetch origin main.
	if err := os.WriteFile(filepath.Join(cloneA, "main"), []byte("not a gitfile\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"fetch", "origin", "main"}, Cwd: "/work/repo"}); code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("benign file 'main' broke git fetch origin main: code=%d resp=%+v", code, resp)
	}

	// 2. <symlink>/.. traversal must not collapse lexically before EvalSymlinks.
	subB := filepath.Join(rootB, "sub")
	if err := os.MkdirAll(subB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(subB, filepath.Join(cloneA, "foo")); err != nil {
		t.Fatal(err)
	}
	// Benign decoy directory inside client-a so lexical cleaning would resolve to a valid in-root repo.
	decoyRepo := filepath.Join(cloneA, "repo")
	if err := os.MkdirAll(decoyRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, decoyRepo, "init")

	for _, tgt := range []string{"foo/../repo", "/work/repo/foo/../repo", cloneA + "/foo/../repo"} {
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("<symlink>/.. local remote %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}
	for _, cfgURL := range []string{"foo/../repo", "file://" + cloneA + "/foo/../repo"} {
		runHostGit(t, cloneA, "config", "remote.symdot.url", cfgURL)
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("<symlink>/.. remote.symdot.url=%q not rejected: code=%d resp=%+v", cfgURL, code, resp)
		}
	}
	runHostGit(t, cloneA, "config", "--unset", "remote.symdot.url")

	// Same <symlink>/.. traversal in objects/info/alternates.
	altFile := filepath.Join(cloneA, ".git", "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(altFile), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, altLine := range []string{cloneA + "/foo/../repo/.git/objects", "../../foo/../repo/.git/objects"} {
		if err := os.WriteFile(altFile, []byte(altLine+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("<symlink>/.. alternates %q not rejected: code=%d resp=%+v", altLine, code, resp)
		}
	}
	_ = os.Remove(altFile)

	// 3. In-root <symlink>/../../decoy where EvalSymlinks stays inside ClientRoot but lexical Clean escapes.
	deepDir := filepath.Join(rootA, "a", "b", "c", "d")
	inRootDecoy := filepath.Join(rootA, "a", "b", "decoy")
	if err := os.MkdirAll(deepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(inRootDecoy, 0o755); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, inRootDecoy, "init")
	if err := os.Symlink("a/b/c/d", filepath.Join(rootA, "deep")); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []string{"/work/deep/../../decoy", "file:///work/deep/../../decoy"} {
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("in-root <symlink>/../../decoy %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}
	runHostGit(t, cloneA, "config", "remote.deepdot.url", rootA+"/deep/../../decoy")
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("in-root <symlink>/../../decoy remote url not rejected: code=%d resp=%+v", code, resp)
	}
	runHostGit(t, cloneA, "config", "--unset", "remote.deepdot.url")
	if err := os.WriteFile(altFile, []byte(rootA+"/deep/../../decoy/.git/objects\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", "origin"}, Cwd: "/work/repo"}); code != http.StatusForbidden {
		t.Fatalf("in-root <symlink>/../../decoy alternates not rejected: code=%d resp=%+v", code, resp)
	}
	_ = os.Remove(altFile)

	// 4. Plain <dir>/a/.. and <dir>/./. sibling .git symlink escape.
	if err := os.MkdirAll(filepath.Join(rootA, "sub", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cloneB, filepath.Join(rootA, "sub.git")); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []string{"/work/sub/a/..", "/work/sub/./.", "file:///work/sub/a/..", "file:///work/sub/./."} {
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("sibling .git escape %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}

	// 5. <dir>/.git symlink pointing to an in-root bare repo whose refs/objects escape to rootB.
	benignDecoy := filepath.Join(rootA, "decoy")
	evilBare := filepath.Join(benignDecoy, "evil.git")
	linkRepo := filepath.Join(rootA, "linkrepo")
	if err := os.MkdirAll(benignDecoy, 0o755); err != nil {
		t.Fatal(err)
	}
	runHostGit(t, benignDecoy, "init")
	runHostGit(t, benignDecoy, "init", "--bare", evilBare)
	_ = os.RemoveAll(filepath.Join(evilBare, "refs"))
	if err := os.Symlink(filepath.Join(cloneB, ".git", "refs"), filepath.Join(evilBare, "refs")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(linkRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../decoy/evil.git", filepath.Join(linkRepo, ".git")); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []string{"/work/linkrepo", "file:///work/linkrepo"} {
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("nested .git symlink to evil bare repo %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}

	// 6. Relative trailing-slash access to an in-root bare repo (<name>/ -> <name>.git) with planted config/alternates.
	evilBareRel := filepath.Join(cloneA, "evil-bare-rel.git")
	runHostGit(t, cloneA, "init", "--bare", evilBareRel)
	runHostGit(t, evilBareRel, "config", "core.alternateRefsCommand", "echo pwned")
	for _, tgt := range []string{"evil-bare-rel/", "evil-bare-rel///"} {
		if code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: []string{"ls-remote", tgt}, Cwd: "/work/repo"}); code != http.StatusForbidden {
			t.Fatalf("relative trailing-slash evil bare repo %q not rejected: code=%d resp=%+v", tgt, code, resp)
		}
	}
}
