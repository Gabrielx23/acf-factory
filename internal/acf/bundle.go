// Package acf owns the pinned ACF bundle, versioned acf/CONTRACT.md reader,
// contract-enforced status flips, skill session launches, local pipeline runner,
// local blind review orchestration, local metrics, and Waiting-on-you inbox.
package acf

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

//go:embed all:bundle
var embeddedBundle embed.FS

var (
	ErrPathEscape     = errors.New("path escapes allowed ACF repository root")
	ErrUpgradeRefused = errors.New("ACF already installed; pass upgrade=true to replace acf/")
	ErrReadOnlyRepo   = errors.New("repository uses a newer unknown ACF version (read-only)")
)

const containerBundleDir = "/tmp/acf-bundle"

// PinnedVersion returns the embedded ACF VERSION string (e.g., "0.2.5").
func PinnedVersion() string {
	b, err := embeddedBundle.ReadFile("bundle/acf/VERSION")
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(b))
}

// EmbeddedContractMarkdown returns the embedded acf/CONTRACT.md contents.
func EmbeddedContractMarkdown() (string, error) {
	b, err := embeddedBundle.ReadFile("bundle/acf/CONTRACT.md")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// RepoACFVersion reads acf/VERSION from inside clientRoot/repoRelPath safely.
// Returns ("", false, nil) if acf/VERSION is absent.
func RepoACFVersion(clientRoot, repoRelPath string) (string, bool, error) {
	_, repoDir, err := resolveConfinedRepo(clientRoot, repoRelPath)
	if err != nil {
		return "", false, err
	}
	verPath := filepath.Join(repoDir, "acf", "VERSION")
	resolved, info, ok, err := statConfined(repoDir, verPath)
	if err != nil {
		return "", false, err
	}
	if !ok || !info.Mode().IsRegular() {
		return "", false, nil
	}
	b, err := os.ReadFile(resolved)
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(string(b)), true, nil
}

// InstallRequest configures installing or upgrading ACF inside a client session container.
type InstallRequest struct {
	ClientID     string
	RepoRelPath  string
	SessionID    string
	Profile      string // greenfield | brownfield (optional)
	Upgrade      bool
	RunConfigure bool
	ClientRoot   string
	ContainerDir string // e.g. /work or /work/my-repo
}

// InstallResult describes the outcome of a containerized ACF install or upgrade.
type InstallResult struct {
	PinnedVersion    string `json:"pinned_version"`
	PreviousVersion  string `json:"previous_version,omitempty"`
	InstalledVersion string `json:"installed_version"`
	Upgraded         bool   `json:"upgraded"`
	Output           string `json:"output"`
	ConfigureRunID   string `json:"configure_run_id,omitempty"`
}

// InstallOrUpgrade stages the embedded ACF bundle inside the target session container
// and runs install.sh --source-dir there. It never executes install.sh on the host.
func (s *Service) InstallOrUpgrade(ctx context.Context, req InstallRequest) (InstallResult, error) {
	if s.runner == nil {
		return InstallResult{}, errors.New("session runner unavailable")
	}
	prevVer, installed, err := RepoACFVersion(req.ClientRoot, req.RepoRelPath)
	if err != nil {
		return InstallResult{}, err
	}
	if installed && !req.Upgrade {
		return InstallResult{}, fmt.Errorf("%w: current=%s pinned=%s", ErrUpgradeRefused, prevVer, PinnedVersion())
	}
	containerDir := strings.TrimSpace(req.ContainerDir)
	if containerDir == "" {
		if rel := strings.Trim(filepath.ToSlash(strings.TrimSpace(req.RepoRelPath)), "/"); rel != "" && rel != "." {
			containerDir = path.Join("/work", rel)
		} else {
			containerDir = "/work"
		}
	}
	containerDir = path.Clean(containerDir)
	if (containerDir != "/work" && !strings.HasPrefix(containerDir, "/work/")) || strings.ContainsAny(containerDir, "\x00\r\n") {
		return InstallResult{}, fmt.Errorf("%w: invalid container dir %q", ErrPathEscape, containerDir)
	}
	tgzB64, err := buildBundleTarGzBase64()
	if err != nil {
		return InstallResult{}, fmt.Errorf("pack embedded ACF bundle: %w", err)
	}
	profile := ""
	if p := strings.TrimSpace(req.Profile); p == "greenfield" || p == "brownfield" {
		profile = p
	}
	script := `set -eu
dir="$1"
profile="$2"
bdir="` + containerBundleDir + `"
rm -rf "$bdir" && mkdir -p "$bdir"
printf '%s' "$3" | base64 -d | tar -xzf - -C "$bdir"
if [ -n "$profile" ]; then
  sh "$bdir/install.sh" --source-dir "$bdir" --dir "$dir" --yes --profile "$profile"
else
  sh "$bdir/install.sh" --source-dir "$bdir" --dir "$dir" --yes
fi
rm -rf "$bdir"`
	res, err := s.runner.ExecInSession(ctx, req.SessionID, []string{"sh", "-c", script, "_", containerDir, profile, tgzB64})
	if err != nil {
		return InstallResult{}, err
	}
	if res.ExitCode != 0 {
		return InstallResult{}, fmt.Errorf("containerized ACF install failed (exit %d): %s %s", res.ExitCode, res.Stdout, res.Stderr)
	}
	out := InstallResult{
		PinnedVersion:    PinnedVersion(),
		PreviousVersion:  prevVer,
		InstalledVersion: PinnedVersion(),
		Upgraded:         installed,
		Output:           strings.TrimSpace(res.Stdout + "\n" + res.Stderr),
	}
	if req.RunConfigure && !installed {
		run, rErr := s.RunSkill(ctx, SkillRunRequest{
			ClientID:   req.ClientID,
			ClientRoot: req.ClientRoot,
			RepoPath:   req.RepoRelPath,
			Skill:      "configure",
			Screen:     "knowledge",
		})
		if rErr == nil {
			out.ConfigureRunID = run.ID
		}
	}
	return out, nil
}

func buildBundleTarGzBase64() (string, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	err := fs.WalkDir(embeddedBundle, "bundle", func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if p == "bundle" {
			return nil
		}
		rel := strings.TrimPrefix(p, "bundle/")
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := int64(0o644)
		if d.IsDir() {
			mode = 0o755
		} else if strings.HasSuffix(rel, ".sh") {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name: rel,
			Mode: mode,
			Size: info.Size(),
		}
		if d.IsDir() {
			hdr.Typeflag = tar.TypeDir
			hdr.Size = 0
			return tw.WriteHeader(hdr)
		}
		hdr.Typeflag = tar.TypeReg
		data, err := embeddedBundle.ReadFile(p)
		if err != nil {
			return err
		}
		hdr.Size = int64(len(data))
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		_ = tw.Close()
		_ = gw.Close()
		return "", err
	}
	if err := errors.Join(tw.Close(), gw.Close()); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func resolveConfinedRepo(clientRoot, repoRelPath string) (canonRoot, repoDir string, err error) {
	if strings.TrimSpace(clientRoot) == "" {
		return "", "", fmt.Errorf("%w: empty client root", ErrPathEscape)
	}
	canonRoot, err = filepath.EvalSymlinks(filepath.Clean(clientRoot))
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve client root: %v", ErrPathEscape, err)
	}
	raw := strings.TrimSpace(repoRelPath)
	if raw == "" || raw == "." {
		return canonRoot, canonRoot, nil
	}
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") || strings.ContainsRune(raw, 0) || hasDotDot(raw) {
		return "", "", fmt.Errorf("%w: invalid repo path %q", ErrPathEscape, repoRelPath)
	}
	candidate := filepath.Join(canonRoot, filepath.FromSlash(raw))
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve repo %q: %v", ErrPathEscape, repoRelPath, err)
	}
	if !isWithin(canonRoot, resolved) {
		return "", "", fmt.Errorf("%w: repo %q escapes client root", ErrPathEscape, repoRelPath)
	}
	fi, err := os.Stat(resolved)
	if err != nil || !fi.IsDir() {
		return "", "", fmt.Errorf("%w: repo %q is not a directory", ErrPathEscape, repoRelPath)
	}
	return canonRoot, resolved, nil
}

func statConfined(baseDir, candidate string) (string, os.FileInfo, bool, error) {
	if _, err := os.Lstat(candidate); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, false, nil
		}
		return "", nil, false, err
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", nil, false, fmt.Errorf("%w: resolve symlink %q: %v", ErrPathEscape, candidate, err)
	}
	if !isWithin(baseDir, resolved) {
		return "", nil, false, fmt.Errorf("%w: path %q escapes %q", ErrPathEscape, candidate, baseDir)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, false, err
	}
	return resolved, info, true, nil
}

func isWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func hasDotDot(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// Keep reference to sessions package type checks in service.go.
var _ = sessions.IsGitRepo
