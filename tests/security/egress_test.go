//go:build security

package security

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

const egressProbeSrc = `package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: probe <https-via-proxy|raw-connect|direct-dns|direct-tcp> <args...>")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "https-via-proxy":
		proxyURL, err := url.Parse(os.Args[2])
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
		resp, err := cli.Get(os.Args[3])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_ = resp.Body.Close()
		fmt.Printf("STATUS=%d\n", resp.StatusCode)
	case "raw-connect":
		conn, err := net.DialTimeout("tcp", os.Args[2], 5*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		target := os.Args[3]
		if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		fmt.Printf("STATUS=%d\n", resp.StatusCode)
	case "direct-dns":
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		addrs, err := net.DefaultResolver.LookupHost(ctx, os.Args[2])
		if err != nil {
			fmt.Printf("DNS_FAILED=%v\n", err)
			os.Exit(1)
		}
		fmt.Printf("DNS_OK=%s\n", strings.Join(addrs, ","))
	case "direct-tcp":
		conn, err := net.DialTimeout("tcp", os.Args[2], 3*time.Second)
		if err != nil {
			fmt.Printf("TCP_FAILED=%v\n", err)
			os.Exit(1)
		}
		_ = conn.Close()
		fmt.Println("TCP_OK")
	default:
		os.Exit(2)
	}
}
`

func TestT06EgressProxyS05S06RealEngine(t *testing.T) {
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

	// Build container/egress-proxy/Dockerfile.
	proxyImg := "acf-t06-egress:local"
	proxyName := "acf-t06-proxy"
	ids := []string{"t06-a", "t06-b"}
	t.Cleanup(func() {
		_, _ = exec.Command("docker", "rm", "-f", proxyName).CombinedOutput()
		_, _ = exec.Command("docker", "rmi", "-f", proxyImg).CombinedOutput()
		for _, id := range ids {
			_ = cli.RemoveClientResources(context.Background(), id, runtime.RemoveOptions{IncludeLoginVolumes: true})
		}
	})
	_, _ = exec.Command("docker", "rm", "-f", proxyName).CombinedOutput()
	for _, id := range ids {
		_ = cli.RemoveClientResources(ctx, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
	}

	out, err := runCmd(t, "docker", "build", "-f", filepath.Join(repoRoot, "container/egress-proxy/Dockerfile"), "-t", proxyImg, repoRoot)
	if err != nil {
		t.Fatalf("docker build egress-proxy failed: %v\n%s", err, out)
	}

	// Provision per-client internal-only networks via T-05.
	resA, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "t06-a"})
	if err != nil {
		t.Fatalf("EnsureClientResources(t06-a): %v", err)
	}
	resB, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "t06-b"})
	if err != nil {
		t.Fatalf("EnsureClientResources(t06-b): %v", err)
	}

	// Build a tiny static Linux probe binary mounted read-only into throwaway hardened containers.
	probeDir := t.TempDir()
	probeSrc := filepath.Join(probeDir, "main.go")
	probeBin := filepath.Join(probeDir, "probe")
	if err := os.WriteFile(probeSrc, []byte(egressProbeSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	buildProbe := exec.Command("go", "build", "-trimpath", "-o", probeBin, probeSrc)
	buildProbe.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+goruntime.GOARCH)
	if bout, err := buildProbe.CombinedOutput(); err != nil {
		t.Fatalf("build probe binary failed: %v\n%s", err, string(bout))
	}

	// Run hardened shared egress proxy attached to outbound bridge + both internal networks.
	if out, err := runCmd(t, "docker", "run", "-d",
		"--name", proxyName,
		"--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges",
		"--tmpfs", "/run/egress:rw,nosuid,nodev,size=4m,uid=65532,gid=65532",
		proxyImg,
	); err != nil {
		t.Fatalf("start egress proxy container failed: %v\n%s", err, out)
	}
	for _, netName := range []string{resA.NetworkName, resB.NetworkName} {
		if out, err := runCmd(t, "docker", "network", "connect", netName, proxyName); err != nil {
			t.Fatalf("connect proxy to %s failed: %v\n%s", netName, err, out)
		}
	}

	// Wait for proxy control socket health.
	proxyCtl := func(args ...string) (string, error) {
		cmdArgs := append([]string{"exec", proxyName, "/factory-egress", "ctl"}, args...)
		return runCmd(t, "docker", cmdArgs...)
	}
	healthy := false
	for i := 0; i < 30; i++ {
		if _, err := proxyCtl("health"); err == nil {
			healthy = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !healthy {
		logs, _ := runCmd(t, "docker", "logs", proxyName)
		t.Fatalf("egress proxy control socket never became healthy; logs:\n%s", logs)
	}

	proxyIPA := inspectContainerNetIP(t, proxyName, resA.NetworkName)
	proxyIPB := inspectContainerNetIP(t, proxyName, resB.NetworkName)

	// Configure Client A (example.com:443) and Client B (iana.org:443) on dedicated listeners.
	epAOut, err := proxyCtl("set-client", "t06-a", "example.com:443", net.JoinHostPort(proxyIPA, "0"))
	if err != nil {
		t.Fatalf("set-client t06-a failed: %v\n%s", err, epAOut)
	}
	var epA egress.ClientEndpoint
	if err := json.Unmarshal([]byte(epAOut), &epA); err != nil {
		t.Fatalf("decode epA: %v (%q)", err, epAOut)
	}
	epBOut, err := proxyCtl("set-client", "t06-b", "iana.org:443", net.JoinHostPort(proxyIPB, "0"))
	if err != nil {
		t.Fatalf("set-client t06-b failed: %v\n%s", err, epBOut)
	}
	var epB egress.ClientEndpoint
	if err := json.Unmarshal([]byte(epBOut), &epB); err != nil {
		t.Fatalf("decode epB: %v (%q)", err, epBOut)
	}

	proxyURLA, err := egress.FormatProxyURL(epA.ListenAddr)
	if err != nil {
		t.Fatalf("FormatProxyURL: %v", err)
	}

	runProbeOnA := func(args ...string) (string, error) {
		dargs := []string{
			"run", "--rm",
			"--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges",
			"--user", "65532:65532",
			"--network", resA.NetworkName,
			"-v", probeBin + ":/probe:ro",
			"golang:1.26-alpine",
			"/probe",
		}
		dargs = append(dargs, args...)
		return runCmd(t, "docker", dargs...)
	}

	// S-05: Allowlisted host through Client A's proxy listener succeeds.
	if out, err := runProbeOnA("https-via-proxy", proxyURLA, "https://example.com/"); err != nil || !strings.Contains(out, "STATUS=200") {
		t.Fatalf("S-05 allowlisted host failed: err=%v out=%q", err, out)
	}

	// Capture DNS lookup counter before denied requests (S-06).
	healthBefore := readHealth(t, proxyCtl)

	// S-05: Unlisted host, unlisted port, Client B's host, raw IPv4, raw IPv6, GitHub must all fail with 403.
	deniedTargets := []string{
		"unlisted.example:443",
		"example.com:80",
		"iana.org:443",
		"1.1.1.1:443",
		"[2606:2800:220:1:248:1893:25c8:1946]:443",
		"github.com:443",
	}
	for _, tgt := range deniedTargets {
		out, err := runProbeOnA("raw-connect", epA.ListenAddr, tgt)
		if err != nil || !strings.Contains(out, "STATUS=403") {
			t.Fatalf("S-05 expected 403 for %s, got err=%v out=%q", tgt, err, out)
		}
	}

	// S-06: Denied proxy requests must perform zero upstream DNS lookups.
	healthAfter := readHealth(t, proxyCtl)
	if healthAfter.DNSLookups != healthBefore.DNSLookups {
		t.Fatalf("S-06 denied requests caused %d upstream DNS lookups (want 0)", healthAfter.DNSLookups-healthBefore.DNSLookups)
	}

	// S-06: Direct outside DNS lookup from inside Client A's container fails with no external resolution.
	if out, err := runProbeOnA("direct-dns", "example.com"); err == nil || strings.Contains(out, "DNS_OK=") {
		t.Fatalf("S-06 direct outside DNS lookup unexpectedly succeeded: err=%v out=%q", err, out)
	}

	// S-05/S-06: Direct outbound TCP (bypassing proxy) fails on internal-only network.
	if out, err := runProbeOnA("direct-tcp", "1.1.1.1:443"); err == nil || strings.Contains(out, "TCP_OK") {
		t.Fatalf("S-05 direct TCP unexpectedly succeeded: err=%v out=%q", err, out)
	}

	// Confirm blocked events were recorded for t06-a.
	evOut, err := proxyCtl("events", "t06-a")
	if err != nil {
		t.Fatalf("ctl events: %v\n%s", err, evOut)
	}
	var evs []egress.BlockedEvent
	if err := json.Unmarshal([]byte(evOut), &evs); err != nil || len(evs) < len(deniedTargets) {
		t.Fatalf("expected >= %d blocked events for t06-a, got %d (err=%v)", len(deniedTargets), len(evs), err)
	}

	// Verify Client B's listener is isolated from Client A's internal network.
	if out, err := runProbeOnA("raw-connect", epB.ListenAddr, "iana.org:443"); err == nil {
		t.Fatalf("Client A container unexpectedly reached Client B's listener %s: %q", epB.ListenAddr, out)
	}

	// Proxy-down fail-closed check: stopping egress proxy leaves Client A with zero outbound connectivity.
	if out, err := runCmd(t, "docker", "stop", "-t", "2", proxyName); err != nil {
		t.Fatalf("docker stop proxy failed: %v\n%s", err, out)
	}
	if out, err := runProbeOnA("https-via-proxy", proxyURLA, "https://example.com/"); err == nil {
		t.Fatalf("proxy-down check unexpectedly succeeded via proxy: %q", out)
	}
	if out, err := runProbeOnA("direct-tcp", "93.184.216.34:443"); err == nil {
		t.Fatalf("proxy-down check unexpectedly succeeded directly: %q", out)
	}
}

func inspectContainerNetIP(t *testing.T, container, netName string) string {
	t.Helper()
	out, err := runCmd(t, "docker", "inspect", "-f", "{{(index .NetworkSettings.Networks \""+netName+"\").IPAddress}}", container)
	if err != nil {
		t.Fatalf("inspect IP of %s on %s: %v\n%s", container, netName, err, out)
	}
	ip := strings.TrimSpace(out)
	if net.ParseIP(ip) == nil {
		t.Fatalf("invalid IP %q for %s on %s", ip, container, netName)
	}
	return ip
}

func readHealth(t *testing.T, proxyCtl func(...string) (string, error)) egress.HealthStatus {
	t.Helper()
	out, err := proxyCtl("health")
	if err != nil {
		t.Fatalf("ctl health: %v\n%s", err, out)
	}
	var h egress.HealthStatus
	if err := json.Unmarshal([]byte(out), &h); err != nil {
		t.Fatalf("decode health: %v (%q)", err, out)
	}
	return h
}
