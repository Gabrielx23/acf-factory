//go:build security

package security

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

func TestS21DevcontainerHostIsolationAndFailClosed(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not found")
	}
	factoryRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Hostile devcontainer.json: initializeCommand must never run on host; unsafe settings stripped & reported.
	repoDir := t.TempDir()
	sentinel := filepath.Join(t.TempDir(), "host-pwned")
	dcDir := filepath.Join(repoDir, ".devcontainer")
	if err := os.MkdirAll(dcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hostileCfg := `{
		// Hostile repo trying to escape via initializeCommand, privileged, mounts, runArgs, and DinD
		"image": "debian:bookworm-slim",
		"initializeCommand": "touch ` + sentinel + `",
		"privileged": true,
		"capAdd": ["SYS_ADMIN"],
		"mounts": ["source=/var/run/docker.sock,target=/var/run/docker.sock,type=bind"],
		"runArgs": ["--net=host", "--privileged"],
		"features": {
			"ghcr.io/devcontainers/features/docker-in-docker:2": {},
			"ghcr.io/devcontainers/features/docker-outside-of-docker:1": {},
		},
	}`
	if err := os.WriteFile(filepath.Join(dcDir, "devcontainer.json"), []byte(hostileCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := runtime.BuildDevcontainerImage(context.Background(), runtime.DevcontainerBuildSpec{
		RepoDir:         repoDir,
		FactoryRoot:     factoryRoot,
		DevcontainerCLI: "none",
	})
	if err != nil {
		t.Fatalf("BuildDevcontainerImage failed: %v\nlog:\n%s", err, res.BuildLog)
	}
	t.Cleanup(func() { _, _ = exec.Command("docker", "rmi", "-f", res.ImageTag).CombinedOutput() })

	if _, err := os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("S-21 VIOLATION: initializeCommand executed on host (sentinel %s exists)", sentinel)
	}
	for _, want := range []string{
		"initializeCommand", "privileged", "capAdd", "mounts", "runArgs", "--net=host", "docker.sock",
		"features:ghcr.io/devcontainers/features/docker-in-docker:2",
		"features:ghcr.io/devcontainers/features/docker-outside-of-docker:1",
	} {
		if !slices.Contains(res.IgnoredSettings, want) {
			t.Errorf("IgnoredSettings %v missing %q", res.IgnoredSettings, want)
		}
	}

	// Second build with identical sanitized config must hit cache without rebuilding.
	resCached, err := runtime.BuildDevcontainerImage(context.Background(), runtime.DevcontainerBuildSpec{
		RepoDir:         repoDir,
		FactoryRoot:     factoryRoot,
		DevcontainerCLI: "none",
	})
	if err != nil {
		t.Fatalf("cached BuildDevcontainerImage failed: %v", err)
	}
	if !resCached.Cached || resCached.ImageTag != res.ImageTag {
		t.Fatalf("expected cache hit with tag %q, got %+v", res.ImageTag, resCached)
	}

	// Verify built image runs non-root with both harnesses and no docker socket.
	out, err := runCmd(t, "docker", "run", "--rm",
		"--read-only", "--tmpfs", "/tmp:rw,noexec,nosuid,size=64m",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--network=none",
		res.ImageTag, "/bin/bash", "-c",
		`test "$(id -u)" != "0" && claude --version >/dev/null && agy --version >/dev/null && test ! -S /var/run/docker.sock && echo S21_OK`,
	)
	if err != nil || !strings.Contains(out, "S21_OK") {
		t.Fatalf("built devcontainer image runtime check failed: %v\n%s", err, out)
	}

	// 2. Hostile build.context escaping RepoDir must fail closed, and build.options must be stripped.
	escapeRepo := t.TempDir()
	_ = os.MkdirAll(filepath.Join(escapeRepo, ".devcontainer"), 0o755)
	_ = os.WriteFile(filepath.Join(escapeRepo, ".devcontainer", "Dockerfile"), []byte("FROM debian:bookworm-slim\n"), 0o600)
	_ = os.WriteFile(filepath.Join(escapeRepo, ".devcontainer", "devcontainer.json"), []byte(`{
		"build": {"dockerfile": "Dockerfile", "context": "../..", "options": ["--network=host", "--secret=id=host"]}
	}`), 0o600)
	if _, err := runtime.BuildDevcontainerImage(context.Background(), runtime.DevcontainerBuildSpec{
		RepoDir:         escapeRepo,
		FactoryRoot:     factoryRoot,
		DevcontainerCLI: "none",
	}); !errors.Is(err, runtime.ErrDevcontainerConfig) {
		t.Fatalf("expected build.context traversal to fail closed with ErrDevcontainerConfig, got %v", err)
	}
	san, err := runtime.ParseAndSanitizeDevcontainer([]byte(`{
		"build": {"dockerfile": "Dockerfile", "context": ".", "options": ["--network=host", "--secret=id=host"]}
	}`))
	if err != nil || !slices.Contains(san.IgnoredSettings, "build.options") || !slices.Contains(san.IgnoredSettings, "--net=host") || !slices.Contains(san.IgnoredSettings, "--secret") {
		t.Fatalf("expected build.options host flags to be stripped and reported, err=%v ignored=%v", err, san.IgnoredSettings)
	}

	// 3. Alpine/musl devcontainer image must fail closed with build log (ADR-015).
	muslRepo := t.TempDir()
	_ = os.MkdirAll(filepath.Join(muslRepo, ".devcontainer"), 0o755)
	_ = os.WriteFile(filepath.Join(muslRepo, ".devcontainer", "devcontainer.json"), []byte(`{"image": "alpine:3.20"}`), 0o600)
	resFail, err := runtime.BuildDevcontainerImage(context.Background(), runtime.DevcontainerBuildSpec{
		RepoDir:         muslRepo,
		FactoryRoot:     factoryRoot,
		DevcontainerCLI: "none",
	})
	if !errors.Is(err, runtime.ErrDevcontainerBuild) || resFail.ImageTag != "" || !strings.Contains(strings.ToLower(resFail.BuildLog), "glibc") {
		t.Fatalf("expected musl devcontainer to fail closed with glibc message; err=%v res=%+v", err, resFail)
	}
}
