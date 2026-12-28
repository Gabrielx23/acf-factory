package runtime

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
)

const (
	ClaudeVersion = "2.1.352"
	AgyVersion    = "1.6.1"
	AgyBuildID    = "1.6.1-5833254750781440"
)

var (
	ErrUnsupportedLibc = errors.New("unsupported container libc")
	ErrInvalidLayer    = errors.New("invalid factory layer spec")
)

type HarnessArtifact struct {
	Harness, Arch, Libc, URL, HashAlg, Digest string
}

// PinnedHarnessArtifacts returns verified native Linux glibc binaries for arm64 and amd64.
// Note: Upstream Antigravity CLI dropped Linux musl builds (requires glibc; ADR-015 Proposed).
func PinnedHarnessArtifacts() []HarnessArtifact {
	const cBase = "https://downloads.claude.ai/claude-code-releases/" + ClaudeVersion + "/"
	const aBase = "https://storage.googleapis.com/antigravity-public/antigravity-cli/" + AgyBuildID + "/"
	return []HarnessArtifact{
		{"claude", "arm64", "glibc", cBase + "linux-arm64/claude", "sha256", "c8cb45c2b0d99c8ff8c8d5c82bee3164a367da500de74635afb656278edf8588"},
		{"claude", "amd64", "glibc", cBase + "linux-x64/claude", "sha256", "8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa"},
		{"agy", "arm64", "glibc", aBase + "linux-arm/cli_linux_arm64.tar.gz", "sha512", "285b61051acd1d6ff45caf837e7ec8c967fd19ebaae3f9f497f1e1518d90c7eed0cff59a5d210d59f52488655868e405f4fef4cd3d9c9908cd7288edf75cd474"},
		{"agy", "amd64", "glibc", aBase + "linux-x64/cli_linux_x64.tar.gz", "sha512", "30b9f46b8d3574f6b264ea4599d98ef026e32b46e0bcb1605221d8e2796968adf7ab5e5fafefde73719bca5fc3cc481fdc2716061d0463c76961533e3ebcf2c0"},
	}
}

type LayerSpec struct {
	BaseImage, BaseDigest, Arch, Libc string
	SessionUser, SessionHome          string
	SessionUID, SessionGID            int
}

func (s LayerSpec) Validate() error {
	if s.Libc != "" && s.Libc != "glibc" {
		return fmt.Errorf("%w: %q (Phase 1 requires glibc; Antigravity CLI does not support musl/Alpine)", ErrUnsupportedLibc, s.Libc)
	}
	if s.Arch != "" && s.Arch != "arm64" && s.Arch != "amd64" {
		return fmt.Errorf("%w: arch %q", ErrUnsupportedPlatform, s.Arch)
	}
	if s.SessionUID < 0 || s.SessionGID < 0 {
		return fmt.Errorf("%w: session UID/GID cannot be negative", ErrInvalidLayer)
	}
	if strings.EqualFold(strings.TrimSpace(s.SessionUser), "root") {
		return fmt.Errorf("%w: session user cannot be root (ADR-001)", ErrInvalidLayer)
	}
	if h := strings.TrimSpace(s.SessionHome); h != "" {
		clean := path.Clean(h)
		if !path.IsAbs(h) || clean == "/" || clean == "/root" || strings.HasPrefix(clean, "/root/") {
			return fmt.Errorf("%w: session home %q must be a non-root absolute path", ErrInvalidLayer, s.SessionHome)
		}
	}
	return nil
}

// BuildArgs returns Docker build arguments for Dockerfile; zero SessionUID/SessionGID defaults to 1000 (never 0/root).
func (s LayerSpec) BuildArgs() map[string]string {
	uid, gid := s.SessionUID, s.SessionGID
	if uid <= 0 {
		uid = 1000
	}
	if gid <= 0 {
		gid = 1000
	}
	return map[string]string{
		"BASE_IMAGE":     cmp.Or(s.BaseImage, "debian:bookworm-slim"),
		"SESSION_USER":   cmp.Or(s.SessionUser, "agent"),
		"SESSION_UID":    strconv.Itoa(uid),
		"SESSION_GID":    strconv.Itoa(gid),
		"SESSION_HOME":   cmp.Or(s.SessionHome, "/home/agent"),
		"CLAUDE_VERSION": ClaudeVersion,
		"AGY_BUILD":      AgyBuildID,
	}
}

// LayerCacheKey returns a deterministic SHA-256 tag key for caching built session images (ADR-010).
func LayerCacheKey(spec LayerSpec, layerDef []byte) string {
	h := sha256.New()
	args := spec.BuildArgs()
	fmt.Fprintf(h, "%s|%s|%s|%s|%s|%s|%s|%s|%s\n",
		args["BASE_IMAGE"], spec.BaseDigest, spec.Arch, cmp.Or(spec.Libc, "glibc"),
		args["SESSION_USER"], args["SESSION_UID"], args["SESSION_GID"], args["SESSION_HOME"],
		ClaudeVersion+"+"+AgyBuildID)
	for _, a := range PinnedHarnessArtifacts() {
		fmt.Fprintf(h, "%s:%s:%s:%s\n", a.Harness, a.Arch, a.Libc, a.Digest)
	}
	h.Write(layerDef)
	return hex.EncodeToString(h.Sum(nil))
}
