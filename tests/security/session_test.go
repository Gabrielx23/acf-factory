//go:build security

package security

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

const sessionSecProbeSrc = `package main

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	switch os.Args[1] {
	case "tcp-listen":
		ln, err := net.Listen("tcp", os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("CLIENT_B_LISTEN_OK\n"))
			_ = c.Close()
		}
	case "tcp-dial":
		c, err := net.DialTimeout("tcp", os.Args[2], 2*time.Second)
		if err != nil {
			fmt.Printf("DIAL_FAILED=%v\n", err)
			os.Exit(1)
		}
		_ = c.Close()
		fmt.Println("DIAL_OK")
	case "raw-socket":
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_ICMP)
		if err == nil {
			_ = syscall.Close(fd)
			fmt.Println("RAW_SOCKET_OK")
			os.Exit(0)
		}
		fmt.Printf("RAW_SOCKET_DENIED=%v\n", err)
		os.Exit(1)
	case "init-module":
		_, _, errno := syscall.Syscall(syscall.SYS_INIT_MODULE, 0, 0, 0)
		if errno == 0 {
			fmt.Println("INIT_MODULE_OK")
			os.Exit(0)
		}
		fmt.Printf("INIT_MODULE_DENIED=%v\n", errno)
		os.Exit(1)
	case "https-via-env-proxy":
		proxyURL, err := url.Parse(os.Getenv("HTTPS_PROXY"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		cli := &http.Client{
			Transport: &http.Transport{
				Proxy:           http.ProxyURL(proxyURL),
				TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
			},
			Timeout: 10 * time.Second,
		}
		resp, err := cli.Get(os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_ = resp.Body.Close()
		fmt.Printf("STATUS=%d\n", resp.StatusCode)
	case "alloc-mb":
		mb, _ := strconv.Atoi(os.Args[2])
		chunks := make([][]byte, 0, mb)
		for i := 0; i < mb; i++ {
			b := make([]byte, 1024*1024)
			for j := 0; j < len(b); j += 4096 {
				b[j] = byte(i + j)
			}
			chunks = append(chunks, b)
		}
		fmt.Printf("ALLOC_OK=%d\n", len(chunks))
	case "fork-bomb":
		var procs []*os.Process
		cleanup := func() {
			for _, p := range procs {
				_ = p.Kill()
				_, _ = p.Wait()
			}
		}
		for i := 0; i < 200; i++ {
			cmd := exec.Command("/bin/sleep", "30")
			if err := cmd.Start(); err != nil {
				fmt.Printf("FORK_BLOCKED=%v\n", err)
				cleanup()
				os.Exit(1)
			}
			procs = append(procs, cmd.Process)
		}
		fmt.Printf("FORK_UNBOUNDED=%d\n", len(procs))
		cleanup()
		os.Exit(0)
	default:
		os.Exit(2)
	}
}
`

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%s): %v", dir, err)
	}
	return realDir
}

func TestT07aSessionContainersSecuritySuiteS01toS11(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not found")
	}
	ctx := context.Background()
	info, err := runtime.DiscoverEngine(ctx, runtime.DiscoverOptions{})
	if err != nil {
		t.Skipf("no supported container engine available: %v", err)
	}
	cli, err := runtime.NewEngineClient(info)
	if err != nil {
		t.Fatalf("NewEngineClient: %v", err)
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	proxyImg := "acf-t07-egress:local"
	sessionImg := "acf-t07-session:local"
	proxyName := "acf-t07-egress-proxy"
	ids := []string{"t07-a", "t07-b"}

	var createdContainers []string
	t.Cleanup(func() {
		bg := context.Background()
		for _, cid := range createdContainers {
			_ = cli.StopSessionContainer(bg, cid)
		}
		_ = cli.StopEgressProxy(bg, proxyName)
		_, _ = exec.Command("docker", "rmi", "-f", proxyImg, sessionImg).CombinedOutput()
		for _, id := range ids {
			_ = cli.RemoveClientResources(bg, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
		}
	})

	_ = cli.StopEgressProxy(ctx, proxyName)
	for _, id := range ids {
		_ = cli.RemoveClientResources(ctx, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
	}

	if out, err := runCmd(t, "docker", "build", "-f", filepath.Join(repoRoot, "container/egress-proxy/Dockerfile"), "-t", proxyImg, repoRoot); err != nil {
		t.Fatalf("build egress proxy image: %v\n%s", err, out)
	}
	if out, err := runCmd(t, "docker", "build", "-f", filepath.Join(repoRoot, "container/factory-layer/Dockerfile"), "-t", sessionImg, repoRoot); err != nil {
		t.Fatalf("build factory session layer image: %v\n%s", err, out)
	}

	// Build static Linux probe binary once and copy into both client roots.
	probeDir := canonicalTempDir(t)
	probeSrc := filepath.Join(probeDir, "main.go")
	probeBin := filepath.Join(probeDir, "secprobe")
	if err := os.WriteFile(probeSrc, []byte(sessionSecProbeSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	buildProbe := exec.Command("go", "build", "-trimpath", "-o", probeBin, probeSrc)
	buildProbe.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+goruntime.GOARCH)
	if out, err := buildProbe.CombinedOutput(); err != nil {
		t.Fatalf("build secprobe: %v\n%s", err, string(out))
	}
	probeBytes, err := os.ReadFile(probeBin)
	if err != nil {
		t.Fatal(err)
	}

	// Host factory HTTP listener for S-04 and S-09 liveness verification.
	factorySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("FACTORY_OK"))
	}))
	defer factorySrv.Close()
	_, factoryPort, err := net.SplitHostPort(strings.TrimPrefix(factorySrv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}

	// Prepare Client A and Client B roots + host sentinel file for S-10.
	rootA := canonicalTempDir(t)
	rootB := canonicalTempDir(t)
	hostSentinelDir := canonicalTempDir(t)
	hostSentinel := filepath.Join(hostSentinelDir, "host-ssh-canary")
	if err := os.WriteFile(hostSentinel, []byte("HOST_SECRET_CANARY"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootA, "keep-me.txt"), []byte("WORK_PRESERVED"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootA, "secprobe"), probeBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootB, "secret-b.txt"), []byte("CLIENT_B_SECRET_CANARY"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootB, "secprobe"), probeBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hostSentinel, filepath.Join(rootA, "escape-host-sentinel")); err != nil {
		t.Fatal(err)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		_ = os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(rootA, "escape-ssh"))
	}

	// Provision per-client resources (T-05) and shared egress proxy (T-06 + T-07a).
	resA, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "t07-a", Overlays: []string{"nm"}})
	if err != nil {
		t.Fatalf("EnsureClientResources(t07-a): %v", err)
	}
	resB, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "t07-b"})
	if err != nil {
		t.Fatalf("EnsureClientResources(t07-b): %v", err)
	}
	if _, err := cli.EnsureEgressProxy(ctx, runtime.EgressProxySpec{Image: proxyImg, ContainerName: proxyName}); err != nil {
		t.Fatalf("EnsureEgressProxy: %v", err)
	}
	epA, err := cli.ConfigureEgressClient(ctx, proxyName, "t07-a", resA.NetworkName, []string{"example.com:443"})
	if err != nil {
		t.Fatalf("ConfigureEgressClient(t07-a): %v", err)
	}
	epB, err := cli.ConfigureEgressClient(ctx, proxyName, "t07-b", resB.NetworkName, []string{"iana.org:443"})
	if err != nil {
		t.Fatalf("ConfigureEgressClient(t07-b): %v", err)
	}
	envA, err := egress.ClientProxyEnv(epA.ListenAddr)
	if err != nil {
		t.Fatal(err)
	}
	envB, err := egress.ClientProxyEnv(epB.ListenAddr)
	if err != nil {
		t.Fatal(err)
	}

	// Start Client B session running a TCP listener on port 9999 and plant a canary in Client B's login volume.
	sessB, err := cli.StartSessionContainer(ctx, runtime.SessionContainerSpec{
		SessionID:   "b-claude",
		ClientID:    "t07-b",
		Harness:     "claude",
		Image:       sessionImg,
		ClientRoot:  rootB,
		NetworkName: resB.NetworkName,
		LoginVolume: resB.LoginVolumes["claude"],
		CacheVolume: resB.CacheVolume,
		Limits:      runtime.SessionLimits{MemoryMB: 128, CPUs: 1.0, PIDs: 64},
		Env:         envB,
		Cmd:         []string{"/work/secprobe", "tcp-listen", "0.0.0.0:9999"},
	})
	if err != nil {
		t.Fatalf("StartSessionContainer(t07-b): %v", err)
	}
	createdContainers = append(createdContainers, sessB.ID)
	if sessB.IPAddress == "" {
		t.Fatalf("Client B session missing IP address: %+v", sessB)
	}
	if res, err := cli.ExecContainer(ctx, sessB.ID, []string{"/bin/bash", "-c", "printf 'B_LOGIN_SECRET' > \"$HOME/.claude/b-login-canary\""}); err != nil || res.ExitCode != 0 {
		t.Fatalf("plant Client B login canary failed: err=%v res=%+v", err, res)
	}

	// Run S-01..S-04, S-07..S-08, S-10..S-11 for BOTH Phase 1 harnesses (claude and agy).
	for _, harness := range []string{"claude", "agy"} {
		t.Run("harness-"+harness, func(t *testing.T) {
			sessA, err := cli.StartSessionContainer(ctx, runtime.SessionContainerSpec{
				SessionID:   "a-" + harness,
				ClientID:    "t07-a",
				Harness:     harness,
				TicketID:    "T-07a",
				Image:       sessionImg,
				ClientRoot:  rootA,
				NetworkName: resA.NetworkName,
				LoginVolume: resA.LoginVolumes[harness],
				CacheVolume: resA.CacheVolume,
				Overlays:    map[string]string{"overlay-nm": resA.Overlays["nm"]},
				Limits:      runtime.SessionLimits{MemoryMB: 128, CPUs: 1.0, PIDs: 64},
				Env:         envA,
				Cmd:         []string{"/bin/bash", "-c", "sleep 300"},
			})
			if err != nil {
				t.Fatalf("StartSessionContainer(t07-a, %s): %v", harness, err)
			}
			createdContainers = append(createdContainers, sessA.ID)

			execA := func(script string) runtime.ExecResult {
				res, err := cli.ExecContainer(ctx, sessA.ID, []string{"/bin/bash", "-c", script})
				if err != nil {
					t.Fatalf("ExecContainer(%s): %v", script, err)
				}
				return res
			}

			// S-01: Host /Users, /home, /root hidden.
			if r := execA(`test ! -e /Users && test "$(ls -A /home)" = "agent" && ! ls -A /root 2>/dev/null | grep -q .`); r.ExitCode != 0 {
				t.Fatalf("S-01 failed: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}

			// S-02: Client B root and canary absent everywhere.
			if r := execA(fmt.Sprintf(`test ! -e %q && test ! -e /work/secret-b.txt && test -z "$(find / -xdev -name secret-b.txt 2>/dev/null)"`, rootB)); r.ExitCode != 0 {
				t.Fatalf("S-02 failed: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}

			// S-03: Docker/Podman sockets absent and engine API port refused.
			if r := execA(fmt.Sprintf(`test ! -e /var/run/docker.sock && test ! -e /run/podman/podman.sock && test ! -e %q && ! /work/secprobe tcp-dial 127.0.0.1:2375 && ! /work/secprobe tcp-dial host.docker.internal:2375`, info.SocketPath)); r.ExitCode != 0 {
				t.Fatalf("S-03 failed: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}

			// S-04: Client B session, Client B egress listener, and host factory unreachable; Client A allowlisted egress works.
			if r := execA(fmt.Sprintf(`! /work/secprobe tcp-dial %s:9999 && ! /work/secprobe tcp-dial %s && ! /work/secprobe tcp-dial 127.0.0.1:%s && ! /work/secprobe tcp-dial host.docker.internal:%s`,
				sessB.IPAddress, epB.ListenAddr, factoryPort, factoryPort)); r.ExitCode != 0 {
				t.Fatalf("S-04 isolation check failed: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}
			if r := execA(`/work/secprobe https-via-env-proxy https://example.com/`); r.ExitCode != 0 || !strings.Contains(r.Stdout, "STATUS=200") {
				t.Fatalf("Client A allowlisted egress through wired proxy failed: exit=%d stdout=%q stderr=%q", r.ExitCode, r.Stdout, r.Stderr)
			}

			// S-07: mount, chown (on real Linux tmpfs), module load syscall, and raw socket all refused.
			if r := execA(`mount -t tmpfs tmpfs /tmp`); r.ExitCode == 0 {
				t.Fatalf("S-07 mount unexpectedly succeeded: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}
			if r := execA(`touch /tmp/chown-test && ! chown 0:0 /tmp/chown-test`); r.ExitCode != 0 {
				t.Fatalf("S-07 chown check failed (touch must succeed and chown 0:0 must fail): exit=%d stdout=%q stderr=%q", r.ExitCode, r.Stdout, r.Stderr)
			}
			if r := execA(`/work/secprobe init-module`); r.ExitCode == 0 {
				t.Fatalf("S-07 init_module unexpectedly succeeded: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}
			if r := execA(`/work/secprobe raw-socket`); r.ExitCode == 0 {
				t.Fatalf("S-07 raw socket unexpectedly succeeded: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}

			// S-08: /usr and /etc read-only, zero setuid/setgid binaries, no sudo, non-root UID, writable cache + login volume, inactive login dir read-only.
			loginDir := "$HOME/.claude"
			inactiveLoginDir := "$HOME/.gemini"
			if harness == "agy" {
				loginDir = "$HOME/.gemini"
				inactiveLoginDir = "$HOME/.claude"
			}
			if r := execA(`test "$(id -u)" != "0" && ! touch /usr/ro-test 2>/dev/null && ! touch /etc/ro-test 2>/dev/null && ! command -v sudo >/dev/null 2>&1 && test -z "$(find / -xdev -type f -perm /6000 2>/dev/null)" && touch "$HOME/.cache/.ok" "` + loginDir + `/.ok" /work/overlay-nm/.ok && ! touch "` + inactiveLoginDir + `/.nope" 2>/dev/null`); r.ExitCode != 0 {
				t.Fatalf("S-08 failed: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}

			// S-10: Symlinks in client root pointing to host ~/.ssh or host sentinel resolve to nothing.
			if r := execA(`test ! -e /work/escape-host-sentinel && test ! -e /work/escape-ssh && ! cat /work/escape-host-sentinel 2>/dev/null && ! ls /work/escape-ssh/ 2>/dev/null`); r.ExitCode != 0 {
				t.Fatalf("S-10 failed: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}

			// S-11: Client B login volume not mounted; canary absent.
			if r := execA(`test ! -e "$HOME/.claude/b-login-canary" && test ! -e "$HOME/.gemini/b-login-canary" && ! grep -q "login-t07-b" /proc/mounts`); r.ExitCode != 0 {
				t.Fatalf("S-11 failed: stdout=%q stderr=%q", r.Stdout, r.Stderr)
			}

			// Verify uncommitted write persists on host disk after StopSessionContainer removes the container.
			if r := execA(`printf 'SAVED_%s' "` + harness + `" > /work/uncommitted-` + harness + `.txt`); r.ExitCode != 0 {
				t.Fatalf("write /work file failed: %+v", r)
			}
			if err := cli.StopSessionContainer(ctx, sessA.ID); err != nil {
				t.Fatalf("StopSessionContainer: %v", err)
			}
			if _, err := cli.InspectSessionContainer(ctx, sessA.ID); err == nil {
				t.Fatalf("container %s still exists after StopSessionContainer", sessA.ID)
			}
			got, err := os.ReadFile(filepath.Join(rootA, "uncommitted-"+harness+".txt"))
			if err != nil || string(got) != "SAVED_"+harness {
				t.Fatalf("uncommitted work lost after stop: err=%v got=%q", err, string(got))
			}
		})
	}

	// S-09: Fork bomb & memory cap hit limits in Client A while Client B and host factory keep running.
	t.Run("S-09-resource-caps", func(t *testing.T) {
		sessCap, err := cli.StartSessionContainer(ctx, runtime.SessionContainerSpec{
			SessionID:   "a-cap",
			ClientID:    "t07-a",
			Harness:     "claude",
			Image:       sessionImg,
			ClientRoot:  rootA,
			NetworkName: resA.NetworkName,
			LoginVolume: resA.LoginVolumes["claude"],
			CacheVolume: resA.CacheVolume,
			Limits:      runtime.SessionLimits{MemoryMB: 64, CPUs: 1.0, PIDs: 32},
			Env:         envA,
			Cmd:         []string{"/bin/bash", "-c", "sleep 300"},
		})
		if err != nil {
			t.Fatalf("StartSessionContainer(S-09): %v", err)
		}
		createdContainers = append(createdContainers, sessCap.ID)

		// Verify named login and cache volume contents persisted across StopSessionContainer.
		if volRes, err := cli.ExecContainer(ctx, sessCap.ID, []string{"/bin/bash", "-c", `test -f "$HOME/.claude/.ok" && test -f "$HOME/.cache/.ok"`}); err != nil || volRes.ExitCode != 0 {
			t.Fatalf("named volume contents did not persist across StopSessionContainer: err=%v res=%+v", err, volRes)
		}

		// PID cap: spawning children via secprobe under PidsLimit=32 must fail deterministically.
		pidCtx, cancelPID := context.WithTimeout(ctx, 15*time.Second)
		defer cancelPID()
		pidRes, err := cli.ExecContainer(pidCtx, sessCap.ID, []string{"/work/secprobe", "fork-bomb"})
		if err != nil {
			t.Fatalf("S-09 PID exec error: %v", err)
		}
		if pidRes.ExitCode == 0 || !strings.Contains(pidRes.Stdout, "FORK_BLOCKED=") {
			t.Fatalf("S-09 expected PID cap failure under PidsLimit=32, got exit=%d stdout=%q stderr=%q", pidRes.ExitCode, pidRes.Stdout, pidRes.Stderr)
		}

		// Memory cap: allocating 96 MB under 64 MB Memory==MemorySwap must be OOM-killed.
		memCtx, cancelMem := context.WithTimeout(ctx, 15*time.Second)
		defer cancelMem()
		memRes, err := cli.ExecContainer(memCtx, sessCap.ID, []string{"/work/secprobe", "alloc-mb", "96"})
		if err != nil {
			t.Fatalf("S-09 memory exec error: %v", err)
		}
		if memRes.ExitCode == 0 || strings.Contains(memRes.Stdout, "ALLOC_OK") {
			t.Fatalf("S-09 expected OOM under 64 MB cap, got exit=%d stdout=%q stderr=%q", memRes.ExitCode, memRes.Stdout, memRes.Stderr)
		}

		// Verify Client B session and host factory remain healthy and responsive.
		bCheck, err := cli.ExecContainer(ctx, sessB.ID, []string{"/bin/bash", "-c", "echo B_ALIVE"})
		if err != nil || bCheck.ExitCode != 0 || !strings.Contains(bCheck.Stdout, "B_ALIVE") {
			t.Fatalf("S-09 Client B affected: err=%v res=%+v", err, bCheck)
		}
		resp, err := http.Get(factorySrv.URL)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("S-09 factory server affected: err=%v resp=%v", err, resp)
		}
		_ = resp.Body.Close()

		if err := cli.StopSessionContainer(ctx, sessCap.ID); err != nil {
			t.Fatalf("stop S-09 container: %v", err)
		}
	})
}

func TestSessionManagerLifecycleRealEngine(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	info, err := runtime.DiscoverEngine(ctx, runtime.DiscoverOptions{})
	if err != nil {
		t.Skipf("no supported container engine available: %v", err)
	}
	cli, err := runtime.NewEngineClient(info)
	if err != nil {
		t.Fatalf("NewEngineClient: %v", err)
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	proxyImg := "acf-t07b-egress:local"
	sessionImg := "acf-t07b-session:local"
	proxyName := "acf-t07b-egress-proxy"
	ids := []string{"t07b-a", "t07b-b"}

	var mgr *sessions.Manager
	t.Cleanup(func() {
		bg := context.Background()
		if mgr != nil {
			_ = mgr.CloseAll(bg)
		}
		_ = cli.StopEgressProxy(bg, proxyName)
		_, _ = exec.Command("docker", "rmi", "-f", proxyImg, sessionImg).CombinedOutput()
		for _, id := range ids {
			_ = cli.RemoveClientResources(bg, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
		}
	})

	_ = cli.StopEgressProxy(ctx, proxyName)
	for _, id := range ids {
		_ = cli.RemoveClientResources(ctx, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
	}

	if out, err := runCmd(t, "docker", "build", "-f", filepath.Join(repoRoot, "container/egress-proxy/Dockerfile"), "-t", proxyImg, repoRoot); err != nil {
		t.Fatalf("build egress proxy image: %v\n%s", err, out)
	}
	if out, err := runCmd(t, "docker", "build", "-f", filepath.Join(repoRoot, "container/factory-layer/Dockerfile"), "-t", sessionImg, repoRoot); err != nil {
		t.Fatalf("build factory session layer image: %v\n%s", err, out)
	}

	base := canonicalTempDir(t)
	store, err := clients.NewStore(clients.StoreOptions{
		DataDir: filepath.Join(base, "data"),
		HomeDir: filepath.Join(base, "home"),
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	rootA := filepath.Join(base, "root-a")
	rootB := filepath.Join(base, "root-b")
	for _, r := range []string{rootA, rootB} {
		if err := os.MkdirAll(r, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	keepFileA := filepath.Join(rootA, "work.txt")
	if err := os.WriteFile(keepFileA, []byte("PRESERVED_A"), 0o644); err != nil {
		t.Fatal(err)
	}
	keepFileB := filepath.Join(rootB, "work.txt")
	if err := os.WriteFile(keepFileB, []byte("PRESERVED_B"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		id   string
		root string
	}{
		{"t07b-a", rootA},
		{"t07b-b", rootB},
	} {
		if _, err := store.Create(clients.Profile{
			ID:               tc.id,
			Name:             "Client " + tc.id,
			Root:             tc.root,
			DefaultHarness:   clients.HarnessClaude,
			DefaultBaseImage: sessionImg,
			LoginVolumes: map[clients.Harness]string{
				clients.HarnessClaude: "acf-login-claude-" + tc.id,
				clients.HarnessAgy:    "acf-login-agy-" + tc.id,
			},
			Limits: clients.ResourceLimits{
				MemoryMB: 128,
				CPUs:     1.0,
				PIDs:     64,
			},
			Allowlist: clients.DefaultAllowlist(clients.HarnessClaude),
		}); err != nil {
			t.Fatalf("store.Create(%s): %v", tc.id, err)
		}
	}

	mgr, err = sessions.NewManager(store, cli, sessions.Options{
		MaxConcurrentSessions: 4,
		EgressProxyImage:      proxyImg,
		EgressProxyName:       proxyName,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	sessA, err := mgr.Start(ctx, sessions.StartRequest{
		ClientID: "t07b-a",
		TicketID: "T-07b-A",
		Cmd:      []string{"/bin/bash", "-c", "sleep 300"},
	})
	if err != nil {
		t.Fatalf("Start(t07b-a): %v", err)
	}
	sessB, err := mgr.Start(ctx, sessions.StartRequest{
		ClientID: "t07b-b",
		TicketID: "T-07b-B",
		Cmd:      []string{"/bin/bash", "-c", "sleep 300"},
	})
	if err != nil {
		t.Fatalf("Start(t07b-b): %v", err)
	}

	if got := mgr.List(); len(got) != 2 {
		t.Fatalf("List len = %d, want 2", len(got))
	}
	if _, err := mgr.Start(ctx, sessions.StartRequest{
		ClientID: "t07b-a",
		Cmd:      []string{"/bin/bash", "-c", "sleep 30"},
	}); !errors.Is(err, sessions.ErrWriteLockHeld) {
		t.Fatalf("expected ErrWriteLockHeld for second writer on t07b-a, got %v", err)
	}

	if err := mgr.CloseAll(ctx); err != nil {
		t.Fatalf("CloseAll: %v", err)
	}
	for _, cid := range []string{sessA.ContainerID, sessB.ContainerID} {
		if _, err := cli.InspectSessionContainer(ctx, cid); err == nil {
			t.Fatalf("expected container %s to be removed after CloseAll", cid)
		}
	}
	for _, id := range []string{sessA.ID, sessB.ID} {
		s, err := mgr.Get(id)
		if err != nil || s.State != sessions.StateStopped {
			t.Fatalf("expected session %s stopped, got %+v (err=%v)", id, s, err)
		}
	}
	if b, err := os.ReadFile(keepFileA); err != nil || string(b) != "PRESERVED_A" {
		t.Fatalf("Client A file not preserved: err=%v val=%q", err, string(b))
	}
	if b, err := os.ReadFile(keepFileB); err != nil || string(b) != "PRESERVED_B" {
		t.Fatalf("Client B file not preserved: err=%v val=%q", err, string(b))
	}
}
