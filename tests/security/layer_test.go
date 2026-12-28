//go:build security

package security

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runCmd(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

func TestT03FactoryContainerLayerHardened(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not found")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dockerfile := filepath.Join(repoRoot, "container/factory-layer/Dockerfile")

	negBuilds := []struct {
		name, img, wantSub string
		args               []string
	}{
		{"alpine-musl-fails-closed", "acf-t03-test-alpine:local", "glibc", []string{"--build-arg", "BASE_IMAGE=alpine:3.20"}},
		{"root-uid-zero-fails-closed", "acf-t03-test-uid0:local", "session_uid", []string{"--build-arg", "BASE_IMAGE=debian:bookworm-slim", "--build-arg", "SESSION_UID=0"}},
		{"root-uid-leading-zeros-fails-closed", "acf-t03-test-uid00:local", "session_uid", []string{"--build-arg", "BASE_IMAGE=debian:bookworm-slim", "--build-arg", "SESSION_UID=00"}},
		{"root-gid-zero-fails-closed", "acf-t03-test-gid0:local", "session_gid", []string{"--build-arg", "BASE_IMAGE=debian:bookworm-slim", "--build-arg", "SESSION_GID=0"}},
		{"root-home-slash-fails-closed", "acf-t03-test-homeslash:local", "session_home", []string{"--build-arg", "BASE_IMAGE=debian:bookworm-slim", "--build-arg", "SESSION_HOME=/"}},
	}
	for _, nb := range negBuilds {
		t.Run(nb.name, func(t *testing.T) {
			t.Cleanup(func() { _, _ = exec.Command("docker", "rmi", "-f", nb.img).CombinedOutput() })
			buildArgs := append([]string{"build", "-f", dockerfile}, nb.args...)
			buildArgs = append(buildArgs, "-t", nb.img, repoRoot)
			out, err := runCmd(t, "docker", buildArgs...)
			if err == nil || !strings.Contains(strings.ToLower(out), nb.wantSub) {
				t.Fatalf("expected %s to fail closed naming %q; err=%v\n%s", nb.name, nb.wantSub, err, out)
			}
		})
	}

	// Build a synthetic base image with an existing non-root user (vscode 1000:/home/vscode) to verify ADR-010 preservation.
	existingBase := "acf-t03-base-vscode:local"
	baseDir := t.TempDir()
	baseDF := filepath.Join(baseDir, "Dockerfile")
	_ = os.WriteFile(baseDF, []byte("FROM debian:bookworm-slim\nRUN groupadd -g 1000 vscode && useradd -m -u 1000 -g 1000 -d /home/vscode -s /bin/bash vscode\nUSER vscode\n"), 0o600)
	t.Cleanup(func() { _, _ = exec.Command("docker", "rmi", "-f", existingBase).CombinedOutput() })
	if out, err := runCmd(t, "docker", "build", "-f", baseDF, "-t", existingBase, baseDir); err != nil {
		t.Fatalf("build synthetic non-root base failed: %v\n%s", err, out)
	}

	cases := []struct {
		name, baseImage, home, wantUID string
		extraBuildArgs                 []string
	}{
		{"debian-root-base", "debian:bookworm-slim", "/home/agent", "1000", nil},
		{"existing-nonroot-base", existingBase, "/home/vscode", "1000", []string{
			"--build-arg", "SESSION_USER=vscode", "--build-arg", "SESSION_UID=1000",
			"--build-arg", "SESSION_GID=1000", "--build-arg", "SESSION_HOME=/home/vscode",
		}},
		{"custom-nonroot-uid", "debian:bookworm-slim", "/home/dev", "1001", []string{
			"--build-arg", "SESSION_USER=dev", "--build-arg", "SESSION_UID=1001",
			"--build-arg", "SESSION_GID=1001", "--build-arg", "SESSION_HOME=/home/dev",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img := "acf-t03-test-" + tc.name + ":local"
			volC, volA, volW := "acf-t03-"+tc.name+"-c", "acf-t03-"+tc.name+"-a", "acf-t03-"+tc.name+"-w"
			t.Cleanup(func() {
				_, _ = exec.Command("docker", "rmi", "-f", img).CombinedOutput()
				_, _ = exec.Command("docker", "volume", "rm", "-f", volC, volA, volW).CombinedOutput()
			})
			buildArgs := append([]string{"build", "-f", dockerfile, "--build-arg", "BASE_IMAGE=" + tc.baseImage}, tc.extraBuildArgs...)
			buildArgs = append(buildArgs, "-t", img, repoRoot)
			if out, err := runCmd(t, "docker", buildArgs...); err != nil {
				t.Fatalf("docker build (%s) failed: %v\n%s", tc.name, err, out)
			}
			checkScript := strings.Join([]string{
				"set -euo pipefail",
				`test "$(id -u)" = "` + tc.wantUID + `"`,
				"! touch /ro-check 2>/dev/null",
				`! touch "$HOME/.ro" 2>/dev/null`,
				`touch "$HOME/.claude/.w" "$HOME/.gemini/.w" /work/.w && rm -f "$HOME/.claude/.w" "$HOME/.gemini/.w" /work/.w`,
				"! command -v sudo >/dev/null 2>&1",
				`claude --version | grep -q "2.1.352"`,
				`doc="$(claude doctor)"; printf '%s\n' "$doc" | grep -q "Auto-updates: disabled"; printf '%s\n' "$doc" | grep -q "Search: OK"`,
				`claude update | grep -qi "disabled"`,
				`agy --version | grep -q "1.6.1"`,
				"! agy update >/dev/null 2>&1",
				"git --version >/dev/null",
				`git config --system --get-all safe.directory | grep -qx '\*'`,
				"git init -q /work/repo && git -C /work/repo status >/dev/null",
				`out="$(git -C /work/repo push 2>&1)" && exit 1 || printf '%s\n' "$out" | grep -qi "git broker unavailable"`,
				`out="$(git -c alias.p=push p 2>&1)" && exit 1 || printf '%s\n' "$out" | grep -qi "alias"`,
				`out="$(gh pr view 2>&1)" && exit 1 || printf '%s\n' "$out" | grep -qi "git broker unavailable"`,
				`factory-forwarder --version | grep -q "factory-helper"`,
				"echo ALL_OK",
			}, "; ")
			out, err := runCmd(t, "docker", "run", "--rm",
				"--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--network=none",
				"--tmpfs", "/tmp:rw,noexec,nosuid,size=64m",
				"-v", volC+":"+tc.home+"/.claude", "-v", volA+":"+tc.home+"/.gemini", "-v", volW+":/work",
				img, "/bin/bash", "-c", checkScript,
			)
			if err != nil || !strings.Contains(out, "ALL_OK") {
				t.Fatalf("hardened container check (%s) failed: %v\n%s", tc.name, err, out)
			}
		})
	}
}
