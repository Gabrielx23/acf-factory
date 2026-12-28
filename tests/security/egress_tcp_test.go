//go:build security

package security

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

const tcpProbeSrc = `package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	if len(os.Args) < 3 {
		os.Exit(2)
	}
	switch os.Args[1] {
	case "echo":
		conn, err := net.DialTimeout("tcp", os.Args[2], 3*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = io.WriteString(conn, os.Args[3])
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		b, err := io.ReadAll(conn)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Print(string(b))
	case "connect":
		conn, err := net.DialTimeout("tcp", os.Args[2], 3*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", os.Args[3], os.Args[3])
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_ = resp.Body.Close()
		fmt.Printf("STATUS=%d\n", resp.StatusCode)
	default:
		os.Exit(2)
	}
}
`

func startHostEcho(t *testing.T) (int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				b, _ := io.ReadAll(conn)
				_, _ = conn.Write(append([]byte("host-echo:"), b...))
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, func() { _ = ln.Close() }
}

func TestT21PlainTCPForwardingS19RealEngine(t *testing.T) {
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

	proxyImg := "acf-t21-egress:local"
	sessionImg := "acf-t21-session:local"
	proxyName := "acf-t21-proxy"
	ids := []string{"t21-a", "t21-b"}
	var sessionContID string
	t.Cleanup(func() {
		bg := context.Background()
		if sessionContID != "" {
			_ = cli.StopSessionContainer(bg, sessionContID)
		}
		_, _ = exec.Command("docker", "rm", "-f", proxyName).CombinedOutput()
		_, _ = exec.Command("docker", "rmi", "-f", proxyImg, sessionImg).CombinedOutput()
		for _, id := range ids {
			_ = cli.RemoveClientResources(bg, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
		}
	})
	_, _ = exec.Command("docker", "rm", "-f", proxyName).CombinedOutput()
	for _, id := range ids {
		_ = cli.RemoveClientResources(ctx, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
	}

	if out, err := runCmd(t, "docker", "build", "-f", filepath.Join(repoRoot, "container/egress-proxy/Dockerfile"), "-t", proxyImg, repoRoot); err != nil {
		t.Fatalf("docker build egress-proxy failed: %v\n%s", err, out)
	}
	if out, err := runCmd(t, "docker", "build", "-f", filepath.Join(repoRoot, "container/factory-layer/Dockerfile"), "-t", sessionImg, repoRoot); err != nil {
		t.Fatalf("docker build factory-layer failed: %v\n%s", err, out)
	}

	resA, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "t21-a"})
	if err != nil {
		t.Fatalf("EnsureClientResources(t21-a): %v", err)
	}
	resB, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "t21-b"})
	if err != nil {
		t.Fatalf("EnsureClientResources(t21-b): %v", err)
	}

	// Build static Linux probe binary and place it in Client A's root.
	binDir := canonicalTempDir(t)
	probeSrc := filepath.Join(binDir, "main.go")
	probeBin := filepath.Join(binDir, "probe")
	if err := os.WriteFile(probeSrc, []byte(tcpProbeSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	buildProbe := exec.Command("go", "build", "-trimpath", "-o", probeBin, probeSrc)
	buildProbe.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+goruntime.GOARCH)
	if bout, err := buildProbe.CombinedOutput(); err != nil {
		t.Fatalf("build tcp probe failed: %v\n%s", err, string(bout))
	}
	rootA := canonicalTempDir(t)
	probeBytes, err := os.ReadFile(probeBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootA, "probe"), probeBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	hostPortA, stopHostA := startHostEcho(t)
	defer stopHostA()
	hostPortB, stopHostB := startHostEcho(t)
	defer stopHostB()

	if _, err := cli.EnsureEgressProxy(ctx, runtime.EgressProxySpec{Image: proxyImg, ContainerName: proxyName}); err != nil {
		t.Fatalf("EnsureEgressProxy failed: %v", err)
	}
	epA, err := cli.ConfigureEgressClientWithHostPorts(ctx, proxyName, "t21-a", resA.NetworkName, []string{"example.com:443"}, []int{hostPortA})
	if err != nil {
		t.Fatalf("ConfigureEgressClientWithHostPorts(t21-a) failed: %v", err)
	}
	if _, err := cli.ConfigureEgressClientWithHostPorts(ctx, proxyName, "t21-b", resB.NetworkName, []string{"iana.org:443"}, []int{hostPortB}); err != nil {
		t.Fatalf("ConfigureEgressClientWithHostPorts(t21-b) failed: %v", err)
	}

	envA, err := egress.ClientProxyEnv(epA.ListenAddr)
	if err != nil {
		t.Fatal(err)
	}
	envA["ACF_HOST_PORTS"] = strconv.Itoa(hostPortA)

	sessA, err := cli.StartSessionContainer(ctx, runtime.SessionContainerSpec{
		SessionID: "t21-sess-a", ClientID: "t21-a", Harness: "claude", Image: sessionImg,
		ClientRoot: rootA, NetworkName: resA.NetworkName,
		LoginVolume: resA.LoginVolumes["claude"], CacheVolume: resA.CacheVolume,
		Limits: runtime.SessionLimits{MemoryMB: 256, CPUs: 1.0, PIDs: 128},
		Env:    envA, Cmd: []string{"sleep", "120"},
	})
	if err != nil {
		t.Fatalf("StartSessionContainer(t21-a): %v", err)
	}
	sessionContID = sessA.ID

	// Wait briefly for auto-launched factory-forwarder to write its ready file.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if r, e := cli.ExecContainer(ctx, sessA.ID, []string{"test", "-f", "/tmp/factory-forwarder.ready"}); e == nil && r.ExitCode == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// S-19: Allowlisted host_port is automatically bound on 127.0.0.1:<hostPortA> without manually invoking factory-forwarder.
	resOK, err := cli.ExecContainer(ctx, sessA.ID, []string{"/work/probe", "echo", fmt.Sprintf("127.0.0.1:%d", hostPortA), "s19-ok"})
	if err != nil || resOK.ExitCode != 0 || !strings.Contains(resOK.Stdout, "host-echo:s19-ok") {
		logRes, _ := cli.ExecContainer(ctx, sessA.ID, []string{"cat", "/tmp/factory-forwarder.log"})
		t.Fatalf("S-19 auto-forwarded host_port failed: err=%v res=%+v fwdLog=%q", err, resOK, logRes.Stdout)
	}

	// S-19: Allowlisted external_tcp (example.com:443) forwarded via proxy CONNECT succeeds.
	resExt, err := cli.ExecContainer(ctx, sessA.ID, []string{"/work/probe", "connect", epA.ListenAddr, "example.com:443"})
	if err != nil || resExt.ExitCode != 0 || !strings.Contains(resExt.Stdout, "STATUS=200") {
		t.Fatalf("S-19 allowed external_tcp CONNECT failed: err=%v res=%+v", err, resExt)
	}

	// S-19: Client B's host_port and external_tcp, unlisted host_port, unlisted external_tcp, and raw IP must all return 403.
	for _, tgt := range []string{
		fmt.Sprintf("host.acf.internal:%d", hostPortB),
		"iana.org:443",
		"host.acf.internal:65432",
		"unlisted.example:5432",
		fmt.Sprintf("127.0.0.1:%d", hostPortA),
	} {
		resDeny, err := cli.ExecContainer(ctx, sessA.ID, []string{"/work/probe", "connect", epA.ListenAddr, tgt})
		if err != nil || resDeny.ExitCode != 0 || !strings.Contains(resDeny.Stdout, "STATUS=403") {
			t.Fatalf("S-19 expected 403 for %s, got err=%v res=%+v", tgt, err, resDeny)
		}
	}

	// Host service down -> auto-launched factory-forwarder surfaces clear connection refused / host service down error.
	stopHostA()
	_, _ = cli.ExecContainer(ctx, sessA.ID, []string{"/work/probe", "echo", fmt.Sprintf("127.0.0.1:%d", hostPortA), "ping"})
	time.Sleep(200 * time.Millisecond)
	logRes, err := cli.ExecContainer(ctx, sessA.ID, []string{"cat", "/tmp/factory-forwarder.log"})
	if err != nil || !strings.Contains(logRes.Stdout, "connection refused / host service down") {
		t.Fatalf("expected clear host-down error in /tmp/factory-forwarder.log, got err=%v log=%q stderr=%q", err, logRes.Stdout, logRes.Stderr)
	}
}
