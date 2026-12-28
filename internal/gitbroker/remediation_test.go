package gitbroker

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestGitCloneAllowedAndRefused(t *testing.T) {
	base := canonicalTempDir(t)
	root := filepath.Join(base, "client")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	upstream, _, _ := initRepoWithUpstream(t, root)
	outUpstream, _, _ := initRepoWithUpstream(t, outside)

	sockDir := newSocketDir(t)
	b, err := New(sockDir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-clone", ClientID: "acme", ClientRoot: root, ContainerWorkDir: "/work",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Allowed: local clone inside client root.
	code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{
		Tool: "git", Args: []string{"clone", "/work/upstream.git", "/work/cloned"}, Cwd: "/work",
	})
	if code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("allowed git clone failed: code=%d resp=%+v", code, resp)
	}
	if _, err := os.Stat(filepath.Join(root, "cloned", "README.md")); err != nil {
		t.Fatalf("expected cloned README.md: %v", err)
	}

	// Refused: local remote outside client root, dest outside client root, dangerous flags.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"outside remote", []string{"clone", outUpstream, "/work/c2"}},
		{"outside dest", []string{"clone", upstream, filepath.Join(outside, "c3")}},
		{"traversal dest", []string{"clone", upstream, "../escape"}},
		{"config flag", []string{"clone", "-c", "core.hooksPath=/tmp", upstream, "/work/c4"}},
		{"template flag", []string{"clone", "--template=/tmp/tpl", upstream, "/work/c5"}},
		{"upload-pack flag", []string{"clone", "--upload-pack=/bin/sh", upstream, "/work/c6"}},
		{"recurse-submodules", []string{"clone", "--recurse-submodules", upstream, "/work/c7"}},
		{"reference-if-able eq outside", []string{"clone", "--reference-if-able=" + outUpstream, upstream, "/work/c8"}},
		{"reference-if-able sep outside", []string{"clone", "--reference-if-able", outUpstream, upstream, "/work/c9"}},
		{"reference eq outside", []string{"clone", "--reference=" + outUpstream, upstream, "/work/c10"}},
		{"local flag", []string{"clone", "--local", upstream, "/work/c11"}},
		{"shared flag", []string{"clone", "--shared", upstream, "/work/c12"}},
		{"bundle-uri flag", []string{"clone", "--bundle-uri=file://" + outUpstream, upstream, "/work/c13"}},
		{"filter flag", []string{"clone", "--filter=blob:none", upstream, "/work/c14"}},
		{"separate-git-dir flag", []string{"clone", "--separate-git-dir=/tmp/sg", upstream, "/work/c15"}},
		{"unknown flag", []string{"clone", "--unknown-flag", upstream, "/work/c16"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: tc.args, Cwd: "/work"})
			if code != http.StatusForbidden {
				t.Fatalf("expected 403 for %v, got %d resp=%+v", tc.args, code, resp)
			}
		})
	}

	// BadRequest (400): allowlisted value-taking flags with missing or invalid values.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"depth missing", []string{"clone", "--depth"}},
		{"depth zero", []string{"clone", "--depth", "0", upstream, "/work/b1"}},
		{"depth alpha", []string{"clone", "--depth=abc", upstream, "/work/b2"}},
		{"branch missing", []string{"clone", upstream, "/work/b3", "-b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: tc.args, Cwd: "/work"})
			if code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %v, got %d resp=%+v", tc.args, code, resp)
			}
		})
	}

	// Allowed safe clone flags (boolean, value-taking separated, equals, attached short).
	for _, tc := range []struct {
		name string
		args []string
		dest string
	}{
		{"depth sep", []string{"clone", "--no-local", "--depth", "1", "/work/upstream.git", "/work/ok-depth-sep"}, "ok-depth-sep"},
		{"depth eq", []string{"clone", "--no-local", "--depth=1", "/work/upstream.git", "/work/ok-depth-eq"}, "ok-depth-eq"},
		{"branch short sep", []string{"clone", "-q", "--single-branch", "-b", "main", "-o", "upstream", "/work/upstream.git", "/work/ok-branch-sep"}, "ok-branch-sep"},
		{"branch eq", []string{"clone", "--branch=main", "--origin=origin", "/work/upstream.git", "/work/ok-branch-eq"}, "ok-branch-eq"},
		{"branch attached short", []string{"clone", "-bmain", "-j2", "/work/upstream.git", "/work/ok-attached"}, "ok-attached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: tc.args, Cwd: "/work"})
			if code != http.StatusOK || resp.ExitCode != 0 {
				t.Fatalf("allowed clone %v failed: code=%d resp=%+v", tc.args, code, resp)
			}
			if _, err := os.Stat(filepath.Join(root, tc.dest, "README.md")); err != nil {
				t.Fatalf("expected %s/README.md: %v", tc.dest, err)
			}
		})
	}
}

func TestGitCloneSingleArgDefaultDestAndSymlinkEscape(t *testing.T) {
	base := canonicalTempDir(t)
	root := filepath.Join(base, "client")
	outsideNormal := filepath.Join(base, "outside", "empty-normal")
	outsideBare := filepath.Join(base, "outside", "empty-bare")
	for _, d := range []string{
		filepath.Join(root, "onearg"),
		filepath.Join(root, "onearg-bare"),
		filepath.Join(root, "onearg-mirror"),
		filepath.Join(root, "escape-onearg"),
		filepath.Join(root, "escape-bare"),
		outsideNormal,
		outsideBare,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	initRepoWithUpstream(t, root)

	if err := os.Symlink(outsideNormal, filepath.Join(root, "escape-onearg", "upstream")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideBare, filepath.Join(root, "escape-bare", "upstream.git")); err != nil {
		t.Fatal(err)
	}

	sockDir := newSocketDir(t)
	b, err := New(sockDir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ep, err := b.StartSession(context.Background(), SessionSpec{
		SessionID: "sess-clone-1arg", ClientID: "acme", ClientRoot: root, ContainerWorkDir: "/work",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Allowed 1-arg clones derive default destination inside client root.
	for _, tc := range []struct {
		name     string
		cwd      string
		args     []string
		wantFile string
	}{
		{"normal", "/work/onearg", []string{"clone", "/work/upstream.git"}, filepath.Join(root, "onearg", "upstream", "README.md")},
		{"bare", "/work/onearg-bare", []string{"clone", "--bare", "/work/upstream.git"}, filepath.Join(root, "onearg-bare", "upstream.git", "HEAD")},
		{"mirror", "/work/onearg-mirror", []string{"clone", "--mirror", "/work/upstream.git"}, filepath.Join(root, "onearg-mirror", "upstream.git", "HEAD")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: tc.args, Cwd: tc.cwd})
			if code != http.StatusOK || resp.ExitCode != 0 {
				t.Fatalf("allowed 1-arg %v failed: code=%d resp=%+v", tc.args, code, resp)
			}
			if _, err := os.Stat(tc.wantFile); err != nil {
				t.Fatalf("expected %s: %v", tc.wantFile, err)
			}
		})
	}

	// Refused (403): planted symlinks matching derived default clone destinations.
	for _, tc := range []struct {
		name      string
		cwd       string
		args      []string
		checkDirs []string
	}{
		{"symlink escape normal", "/work/escape-onearg", []string{"clone", "/work/upstream.git"}, []string{outsideNormal}},
		{"symlink escape bare", "/work/escape-bare", []string{"clone", "--bare", "/work/upstream.git"}, []string{outsideBare}},
		{"symlink escape mirror", "/work/escape-bare", []string{"clone", "--mirror", "/work/upstream.git"}, []string{outsideBare}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "git", Args: tc.args, Cwd: tc.cwd})
			if code != http.StatusForbidden {
				t.Fatalf("expected 403 for %v in %s, got %d resp=%+v", tc.args, tc.cwd, code, resp)
			}
			for _, d := range tc.checkDirs {
				entries, err := os.ReadDir(d)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 0 {
					t.Fatalf("expected %s to remain empty, got %d entries", d, len(entries))
				}
			}
		})
	}
}
