package runtime

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedHarnessManifestAndCacheKey(t *testing.T) {
	arts := PinnedHarnessArtifacts()
	if len(arts) != 4 {
		t.Fatalf("got %d artifacts; want 4", len(arts))
	}
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", "container", "factory-layer", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	seen := map[string]bool{}
	for _, a := range arts {
		key := a.Harness + "/" + a.Arch + "/" + a.Libc
		seen[key] = true
		wantLen := map[string]int{"sha256": 64, "sha512": 128}[a.HashAlg]
		if len(a.Digest) != wantLen {
			t.Errorf("%s digest len = %d; want %d", key, len(a.Digest), wantLen)
		}
		if _, err := hex.DecodeString(a.Digest); err != nil {
			t.Errorf("%s invalid hex digest: %v", key, err)
		}
		if !strings.Contains(string(dockerfile), a.Digest) {
			t.Errorf("Dockerfile missing pinned digest for %s", key)
		}
	}
	if len(seen) != 4 {
		t.Fatalf("unique targets = %d; want 4", len(seen))
	}

	s1 := LayerSpec{BaseImage: "debian:bookworm-slim", BaseDigest: "sha256:aaa", Arch: "arm64", Libc: "glibc"}
	if err := s1.Validate(); err != nil {
		t.Fatalf("valid glibc spec failed: %v", err)
	}
	if err := (LayerSpec{Arch: "amd64", Libc: "glibc"}).Validate(); err != nil {
		t.Fatalf("valid amd64 spec failed: %v", err)
	}
	if err := (LayerSpec{Arch: "arm64", Libc: "musl"}).Validate(); !errors.Is(err, ErrUnsupportedLibc) {
		t.Fatalf("musl spec err = %v; want ErrUnsupportedLibc", err)
	}
	if err := (LayerSpec{Arch: "386", Libc: "glibc"}).Validate(); !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatalf("386 arch err = %v; want ErrUnsupportedPlatform", err)
	}
	for _, bad := range []LayerSpec{
		{SessionUser: "root"}, {SessionHome: "/root"}, {SessionHome: "/root/"},
		{SessionHome: "/root/sub"}, {SessionHome: "/"}, {SessionHome: "home/agent"},
		{SessionUID: -1}, {SessionGID: -1},
	} {
		if err := bad.Validate(); !errors.Is(err, ErrInvalidLayer) {
			t.Errorf("spec %+v err = %v; want ErrInvalidLayer", bad, err)
		}
	}

	custom := LayerSpec{
		BaseImage: "node:22-bookworm-slim", BaseDigest: "sha256:aaa", Arch: "arm64", Libc: "glibc",
		SessionUser: "vscode", SessionUID: 1001, SessionGID: 1001, SessionHome: "/home/vscode",
	}
	cArgs := custom.BuildArgs()
	if cArgs["BASE_IMAGE"] != "node:22-bookworm-slim" || cArgs["SESSION_USER"] != "vscode" || cArgs["SESSION_UID"] != "1001" || cArgs["SESSION_HOME"] != "/home/vscode" {
		t.Fatalf("unexpected custom build args: %+v", cArgs)
	}
	s2 := s1
	s2.BaseDigest = "sha256:bbb"
	k1, k1b, k2, k3, kCustom := LayerCacheKey(s1, dockerfile), LayerCacheKey(s1, dockerfile), LayerCacheKey(s2, dockerfile), LayerCacheKey(s1, append(dockerfile, '\n')), LayerCacheKey(custom, dockerfile)
	if k1 != k1b || k1 == k2 || k1 == k3 || k1 == kCustom {
		t.Fatalf("cache keys not deterministic/sensitive: k1=%s k2=%s k3=%s kCustom=%s", k1, k2, k3, kCustom)
	}
	args := s1.BuildArgs()
	if args["SESSION_USER"] != "agent" || args["SESSION_UID"] != "1000" || args["CLAUDE_VERSION"] != ClaudeVersion || args["AGY_BUILD"] != AgyBuildID {
		t.Fatalf("unexpected default build args: %+v", args)
	}
	df := string(dockerfile)
	if !strings.Contains(df, `[ ! -f /tmp/factory-forwarder.ready ] || ! kill -0 "$fwd_pid" 2>/dev/null`) ||
		!strings.Contains(df, `exit 1`) {
		t.Fatalf("Dockerfile factory-entrypoint must fail closed when factory-forwarder is not ready")
	}
	if !strings.Contains(df, `git config --system --add safe.directory '*'`) {
		t.Fatalf("Dockerfile must configure system git safe.directory '*' for cross-UID bind mounts")
	}
}
