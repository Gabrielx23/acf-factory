package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestFSAPIAuthAndPickFolder(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var gotPrompt string
	var fakePath string
	var fakeCancel bool
	var fakeErr error

	h := newFactoryHandlerWithDeps("127.0.0.1:7337", tok, FactoryDeps{
		DataDir: t.TempDir(),
		PickFolder: func(_ context.Context, prompt string) (string, bool, error) {
			gotPrompt = prompt
			return fakePath, fakeCancel, fakeErr
		},
	})

	// Unauthenticated requests are rejected.
	for _, path := range []string{"/api/fs/pick-folder", "/api/fs/subfolders"} {
		if rec := doAPIReq(t, h, http.MethodPost, path, "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("POST %s without token = %d; want 401", path, rec.Code)
		}
	}

	// Selected path for root purpose.
	fakePath, fakeCancel, fakeErr = "/clients/acme", false, nil
	rec := doAPIReq(t, h, http.MethodPost, "/api/fs/pick-folder", tok, map[string]string{"purpose": "root"})
	if rec.Code != http.StatusOK {
		t.Fatalf("pick-folder root = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotPrompt != "Select Client Root Folder" {
		t.Fatalf("got prompt %q, want Select Client Root Folder", gotPrompt)
	}
	var resp struct {
		Path      string `json:"path"`
		Cancelled bool   `json:"cancelled"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Path != "/clients/acme" || resp.Cancelled {
		t.Fatalf("unexpected pick-folder resp: %+v", resp)
	}

	// gh-config purpose uses its hardcoded prompt.
	rec = doAPIReq(t, h, http.MethodPost, "/api/fs/pick-folder", tok, map[string]string{"purpose": "gh-config"})
	if rec.Code != http.StatusOK || gotPrompt != "Select GitHub CLI Config Folder" {
		t.Fatalf("pick-folder gh-config = %d prompt=%q", rec.Code, gotPrompt)
	}

	// Empty body defaults to root prompt.
	rec = doAPIReq(t, h, http.MethodPost, "/api/fs/pick-folder", tok, nil)
	if rec.Code != http.StatusOK || gotPrompt != "Select Client Root Folder" {
		t.Fatalf("pick-folder empty body = %d prompt=%q", rec.Code, gotPrompt)
	}

	// Unknown purpose is rejected with 400.
	rec = doAPIReq(t, h, http.MethodPost, "/api/fs/pick-folder", tok, map[string]string{"purpose": "arbitrary; rm -rf /"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("pick-folder unknown purpose = %d; want 400", rec.Code)
	}

	// Cancelled returns 200 cancelled=true.
	fakePath, fakeCancel, fakeErr = "", true, nil
	rec = doAPIReq(t, h, http.MethodPost, "/api/fs/pick-folder", tok, map[string]string{"purpose": "root"})
	if rec.Code != http.StatusOK {
		t.Fatalf("pick-folder cancel = %d body=%s", rec.Code, rec.Body.String())
	}
	var cancelResp struct {
		Path      string `json:"path"`
		Cancelled bool   `json:"cancelled"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cancelResp); err != nil {
		t.Fatal(err)
	}
	if !cancelResp.Cancelled || cancelResp.Path != "" {
		t.Fatalf("unexpected cancel resp: %+v", cancelResp)
	}

	// Unavailable returns 501.
	fakeErr = errFolderPickerUnavailable
	fakeCancel = false
	rec = doAPIReq(t, h, http.MethodPost, "/api/fs/pick-folder", tok, map[string]string{"purpose": "root"})
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("pick-folder unavailable = %d; want 501", rec.Code)
	}
}

func TestFSAPISubfoldersAndValidation(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(tmp, "data")
	root := filepath.Join(tmp, "clients", "acme")
	outside := filepath.Join(tmp, "outside")
	for _, dir := range []string{
		dataDir,
		outside,
		filepath.Join(root, "zeta-docs"),
		filepath.Join(root, "api", ".git"),
		filepath.Join(root, ".hidden"),
		filepath.Join(root, ".worktrees"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linked-dir")); err != nil {
		t.Fatal(err)
	}
	symlinkRoot := filepath.Join(tmp, "symlink-root")
	if err := os.Symlink(root, symlinkRoot); err != nil {
		t.Fatal(err)
	}
	sshRoot := filepath.Join(tmp, "ssh-root")
	if err := os.MkdirAll(filepath.Join(sshRoot, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}

	h := newFactoryHandlerWithDeps("127.0.0.1:7337", tok, FactoryDeps{DataDir: dataDir})

	rec := doAPIReq(t, h, http.MethodPost, "/api/fs/subfolders", tok, map[string]string{"root": root})
	if rec.Code != http.StatusOK {
		t.Fatalf("subfolders valid root = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Root       string           `json:"root"`
		RootKind   string           `json:"root_kind"`
		Subfolders []subfolderEntry `json:"subfolders"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Root != root || resp.RootKind != "plain-folder" {
		t.Fatalf("unexpected root metadata: %+v", resp)
	}
	if len(resp.Subfolders) != 2 {
		t.Fatalf("got %d subfolders (%+v), want 2 (api, zeta-docs)", len(resp.Subfolders), resp.Subfolders)
	}
	if resp.Subfolders[0].Name != "api" || resp.Subfolders[0].Path != "api" || resp.Subfolders[0].Kind != "git" {
		t.Fatalf("subfolders[0] = %+v, want api git", resp.Subfolders[0])
	}
	if resp.Subfolders[1].Name != "zeta-docs" || resp.Subfolders[1].Path != "zeta-docs" || resp.Subfolders[1].Kind != "plain-folder" {
		t.Fatalf("subfolders[1] = %+v, want zeta-docs plain-folder", resp.Subfolders[1])
	}

	// Root itself with .git reports root_kind=git.
	rec = doAPIReq(t, h, http.MethodPost, "/api/fs/subfolders", tok, map[string]string{"root": filepath.Join(root, "api")})
	if rec.Code != http.StatusOK {
		t.Fatalf("subfolders git root = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.RootKind != "git" {
		t.Fatalf("git root_kind = %q, want git", resp.RootKind)
	}

	// Forbidden / invalid roots fail closed with 400.
	badRoots := []string{
		"",
		"relative/path",
		"/",
		filepath.Join(root, "..", "outside"),
		filepath.Join(tmp, "does-not-exist"),
		symlinkRoot,
		sshRoot,
		filepath.Join(sshRoot, ".ssh"),
		dataDir,
	}
	for _, bad := range badRoots {
		rec = doAPIReq(t, h, http.MethodPost, "/api/fs/subfolders", tok, map[string]string{"root": bad})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("subfolders bad root %q = %d body=%s; want 400", bad, rec.Code, rec.Body.String())
		}
	}
}
