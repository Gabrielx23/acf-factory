//go:build security

package security

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

func TestS18ServiceContainerIsolationAndCleanup(t *testing.T) {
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

	sessionImg := "acf-s18-session:local"
	ids := []string{"s18-a", "s18-b"}
	sessA1, sessA2, sessB := "s18-sess-a1", "s18-sess-a2", "s18-sess-b"
	svcVol := "acf-svc-s18-a-postgres"
	var createdSessions []string

	t.Cleanup(func() {
		bg := context.Background()
		for _, cid := range createdSessions {
			_ = cli.StopSessionContainer(bg, cid)
		}
		for _, sid := range []string{sessA1, sessA2, sessB} {
			_ = cli.StopSessionServices(bg, sid)
		}
		_, _ = exec.Command("docker", "volume", "rm", "-f", svcVol).CombinedOutput()
		_, _ = exec.Command("docker", "rmi", "-f", sessionImg).CombinedOutput()
		for _, id := range ids {
			_ = cli.RemoveClientResources(bg, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
		}
	})

	for _, sid := range []string{sessA1, sessA2, sessB} {
		_ = cli.StopSessionServices(ctx, sid)
	}
	_, _ = exec.Command("docker", "volume", "rm", "-f", svcVol).CombinedOutput()
	for _, id := range ids {
		_ = cli.RemoveClientResources(ctx, id, runtime.RemoveOptions{IncludeLoginVolumes: true})
	}

	if out, err := runCmd(t, "docker", "build", "-f", filepath.Join(repoRoot, "container/factory-layer/Dockerfile"), "-t", sessionImg, repoRoot); err != nil {
		t.Fatalf("build factory session layer image: %v\n%s", err, out)
	}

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

	resA, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "s18-a"})
	if err != nil {
		t.Fatalf("EnsureClientResources(s18-a): %v", err)
	}
	resB, err := cli.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: "s18-b"})
	if err != nil {
		t.Fatalf("EnsureClientResources(s18-b): %v", err)
	}

	rootA := canonicalTempDir(t)
	rootB := canonicalTempDir(t)
	for _, r := range []string{rootA, rootB} {
		if err := os.WriteFile(filepath.Join(r, "secprobe"), probeBytes, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Start Client A sessA1's per-session Postgres service container with persistent volume.
	svcA1, err := cli.StartServiceContainer(ctx, runtime.ServiceContainerSpec{
		SessionID:   sessA1,
		ClientID:    "s18-a",
		Name:        "postgres",
		Kind:        runtime.ServicePostgres,
		PersistData: true,
		Env:         map[string]string{"POSTGRES_PASSWORD": "s18-secret-password"},
	})
	if err != nil {
		t.Fatalf("StartServiceContainer(s18-a postgres): %v", err)
	}
	if svcA1.IPAddress == "" {
		t.Fatalf("expected non-empty service IP address: %+v", svcA1)
	}

	wantPrivateNet := "acf-svc-net-s18-a-" + sessA1
	var svcInspect struct {
		Config struct {
			Labels map[string]string
		}
		HostConfig struct {
			Privileged  bool
			CapDrop     []string
			SecurityOpt []string
			Memory      int64
			NetworkMode string
		}
	}
	if code := engineGet(t, info.SocketPath, "/containers/"+svcA1.ID+"/json", &svcInspect); code != http.StatusOK {
		t.Fatalf("inspect service container: HTTP %d", code)
	}
	if svcInspect.HostConfig.Privileged ||
		!slices.Equal(svcInspect.HostConfig.CapDrop, []string{"ALL"}) ||
		!slices.Contains(svcInspect.HostConfig.SecurityOpt, "no-new-privileges:true") ||
		svcInspect.HostConfig.Memory != 512*1024*1024 ||
		svcInspect.HostConfig.NetworkMode != wantPrivateNet {
		t.Fatalf("service container hardening mismatch: %+v", svcInspect.HostConfig)
	}
	if svcInspect.Config.Labels[runtime.LabelManaged] != "true" ||
		svcInspect.Config.Labels[runtime.LabelKind] != runtime.KindService ||
		svcInspect.Config.Labels[runtime.LabelClient] != "s18-a" ||
		svcInspect.Config.Labels[runtime.LabelSession] != sessA1 ||
		svcInspect.Config.Labels[runtime.LabelService] != "postgres" {
		t.Fatalf("service container labels mismatch: %v", svcInspect.Config.Labels)
	}

	// Start two session containers for Client A (sessA1, sessA2) and one for Client B (sessB).
	limits := runtime.SessionLimits{MemoryMB: 256, CPUs: 1.0, PIDs: 128}
	contA1, err := cli.StartSessionContainer(ctx, runtime.SessionContainerSpec{
		SessionID: sessA1, ClientID: "s18-a", Harness: "claude", Image: sessionImg,
		ClientRoot: rootA, NetworkName: resA.NetworkName,
		LoginVolume: resA.LoginVolumes["claude"], CacheVolume: resA.CacheVolume,
		Limits: limits, Cmd: []string{"sleep", "120"},
	})
	if err != nil {
		t.Fatalf("StartSessionContainer(s18-a sessA1): %v", err)
	}
	createdSessions = append(createdSessions, contA1.ID)

	contA2, err := cli.StartSessionContainer(ctx, runtime.SessionContainerSpec{
		SessionID: sessA2, ClientID: "s18-a", Harness: "claude", Image: sessionImg,
		ClientRoot: rootA, NetworkName: resA.NetworkName,
		LoginVolume: resA.LoginVolumes["claude"], CacheVolume: resA.CacheVolume,
		Limits: limits, Cmd: []string{"sleep", "120"},
	})
	if err != nil {
		t.Fatalf("StartSessionContainer(s18-a sessA2): %v", err)
	}
	createdSessions = append(createdSessions, contA2.ID)

	contB, err := cli.StartSessionContainer(ctx, runtime.SessionContainerSpec{
		SessionID: sessB, ClientID: "s18-b", Harness: "claude", Image: sessionImg,
		ClientRoot: rootB, NetworkName: resB.NetworkName,
		LoginVolume: resB.LoginVolumes["claude"], CacheVolume: resB.CacheVolume,
		Limits: limits, Cmd: []string{"sleep", "120"},
	})
	if err != nil {
		t.Fatalf("StartSessionContainer(s18-b): %v", err)
	}
	createdSessions = append(createdSessions, contB.ID)

	// Connect ONLY contA1 to sessA1's private service network.
	if err := cli.ConnectSessionServiceNetwork(ctx, contA1.ID, "s18-a", sessA1); err != nil {
		t.Fatalf("ConnectSessionServiceNetwork(contA1): %v", err)
	}

	// (a) S-18: Owning session contA1 reaches its service by service name.
	resReachA1, err := cli.ExecContainer(ctx, contA1.ID, []string{"/work/secprobe", "tcp-dial", "postgres:5432"})
	if err != nil || resReachA1.ExitCode != 0 || !strings.Contains(resReachA1.Stdout, "DIAL_OK") {
		t.Fatalf("owning session failed to reach service by name: err=%v res=%+v", err, resReachA1)
	}

	// (b) S-18: Same-client different-session contA2 cannot reach sessA1's service by name or IP.
	for _, target := range []string{"postgres:5432", svcA1.IPAddress + ":5432"} {
		resReachA2, err := cli.ExecContainer(ctx, contA2.ID, []string{"/work/secprobe", "tcp-dial", target})
		if err != nil {
			t.Fatalf("ExecContainer(contA2 %s): %v", target, err)
		}
		if resReachA2.ExitCode == 0 || !strings.Contains(resReachA2.Stdout, "DIAL_FAILED") {
			t.Fatalf("S-18 VIOLATION: same-client contA2 reached %s: %+v", target, resReachA2)
		}
	}

	// (c) S-18: Client B's session cannot reach Client A's service container.
	resReachB, err := cli.ExecContainer(ctx, contB.ID, []string{"/work/secprobe", "tcp-dial", svcA1.IPAddress + ":5432"})
	if err != nil {
		t.Fatalf("ExecContainer(contB): %v", err)
	}
	if resReachB.ExitCode == 0 || !strings.Contains(resReachB.Stdout, "DIAL_FAILED") {
		t.Fatalf("S-18 VIOLATION: Client B reached Client A service container: %+v", resReachB)
	}

	// (d) Stopping sessA1 removes svcA1 and its per-session private network while preserving svcA1.VolumeName.
	if err := cli.StopSessionServices(ctx, sessA1); err != nil {
		t.Fatalf("StopSessionServices(sessA1): %v", err)
	}
	if code := engineGet(t, info.SocketPath, "/containers/"+svcA1.ID+"/json", nil); code != http.StatusNotFound {
		t.Fatalf("service container %s still exists after StopSessionServices: HTTP %d", svcA1.ID, code)
	}
	if code := engineGet(t, info.SocketPath, "/networks/"+wantPrivateNet, nil); code != http.StatusNotFound {
		t.Fatalf("session private network %s still exists after StopSessionServices: HTTP %d", wantPrivateNet, code)
	}
	if code := engineGet(t, info.SocketPath, "/volumes/"+svcA1.VolumeName, nil); code != http.StatusOK {
		t.Fatalf("persistent volume %s missing after StopSessionServices: HTTP %d", svcA1.VolumeName, code)
	}
}
