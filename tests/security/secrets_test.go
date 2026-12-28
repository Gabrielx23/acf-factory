//go:build security

package security

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

type secFakeRuntime struct {
	lastEnv map[string]string
}

func (f *secFakeRuntime) EnsureClientResources(_ context.Context, spec runtime.ClientResourceSpec) (runtime.ClientResources, error) {
	return runtime.ClientResources{NetworkName: "net-" + spec.ClientID, CacheVolume: "cache-" + spec.ClientID}, nil
}
func (f *secFakeRuntime) EnsureEgressProxy(_ context.Context, _ runtime.EgressProxySpec) (string, error) {
	return "proxy-id", nil
}
func (f *secFakeRuntime) ConfigureEgressClient(_ context.Context, _, clientID, _ string, _ []string) (runtime.EgressClientEndpoint, error) {
	return runtime.EgressClientEndpoint{ClientID: clientID, ListenAddr: "127.0.0.1:3128"}, nil
}
func (f *secFakeRuntime) StartSessionContainer(_ context.Context, spec runtime.SessionContainerSpec) (runtime.SessionContainerInfo, error) {
	f.lastEnv = spec.Env
	return runtime.SessionContainerInfo{ID: "ctr-" + spec.SessionID, Name: "name-" + spec.SessionID}, nil
}
func (f *secFakeRuntime) StopSessionContainer(_ context.Context, _ string) error { return nil }
func (f *secFakeRuntime) ListSessionContainers(_ context.Context) ([]runtime.SessionContainerInfo, error) {
	return nil, nil
}
func (f *secFakeRuntime) EngineMemorySnapshot(_ context.Context) (runtime.MemorySnapshot, error) {
	return runtime.MemorySnapshot{TotalBytes: 8 << 30, AvailableBytes: 8 << 30}, nil
}

type secMemRunner struct {
	items map[string]string
}

func (r *secMemRunner) Run(_ context.Context, stdin string, _ string, args ...string) (string, string, int, error) {
	if len(args) > 0 && args[0] == "-i" {
		fields := strings.Fields(strings.TrimSpace(stdin))
		if len(fields) == 0 || fields[0] != "add-generic-password" {
			return "", "bad interactive cmd", 2, errors.New("exit 2")
		}
		var svc, hexVal string
		for i := 1; i+1 < len(fields); i++ {
			switch fields[i] {
			case "-s":
				svc = fields[i+1]
			case "-w":
				return "", "argv -w forbidden", 2, errors.New("exit 2")
			case "-X":
				hexVal = fields[i+1]
			}
		}
		raw, err := hex.DecodeString(hexVal)
		if err != nil {
			return "", "bad hex", 2, err
		}
		r.items[svc] = string(raw)
		return "", "", 0, nil
	}
	var svc string
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-s":
			svc = args[i+1]
		case "-w":
			return "", "argv -w forbidden", 2, errors.New("exit 2")
		}
	}
	switch args[0] {
	case "find-generic-password":
		v, ok := r.items[svc]
		if !ok {
			return "", "could not be found in the keychain", 44, errors.New("exit 44")
		}
		return v + "\n", "", 0, nil
	case "delete-generic-password":
		if _, ok := r.items[svc]; !ok {
			return "", "could not be found in the keychain", 44, errors.New("exit 44")
		}
		delete(r.items, svc)
		return "", "", 0, nil
	}
	return "", "unsupported", 2, errors.New("exit 2")
}

// S-20: Per-client secret isolation and zero secret leakage in profiles, disk, or audit log.
func TestSecrets_S20_IsolationAndZeroLeakage(t *testing.T) {
	ctx := context.Background()
	base := canonicalTempDir(t)
	home := filepath.Join(base, "home")
	dataDir := filepath.Join(base, "data")
	rootA := filepath.Join(base, "client-a")
	rootB := filepath.Join(base, "client-b")
	for _, d := range []string{home, dataDir, rootA, rootB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	cStore, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: home})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, root string }{{"client-a", rootA}, {"client-b", rootB}} {
		if _, err := cStore.Create(clients.Profile{
			ID: tc.id, Name: tc.id, Root: tc.root, DefaultHarness: clients.HarnessClaude,
			DefaultBaseImage: "alpine:3.20", Allowlist: clients.DefaultAllowlist(clients.HarnessClaude),
			SecretNames: []string{"API_TOKEN"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	secStore, err := clients.NewOSSecretStore("darwin", &secMemRunner{items: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	secretA, secretB := "s3cr3t-client-a-val", "s3cr3t-client-b-val"
	if err := secStore.Set(ctx, "client-a", "API_TOKEN", secretA); err != nil {
		t.Fatal(err)
	}
	if err := secStore.Set(ctx, "client-b", "API_TOKEN", secretB); err != nil {
		t.Fatal(err)
	}
	if err := secStore.Set(ctx, "client-b", "ONLY_B", "only-b-val"); err != nil {
		t.Fatal(err)
	}

	if _, err := clients.ResolveSecrets(ctx, secStore, "client-a", []string{"ONLY_B"}); !errors.Is(err, clients.ErrSecretNotFound) {
		t.Fatalf("cross-client secret access succeeded or wrong err: %v", err)
	}

	recA, err := cStore.Get("client-a")
	if err != nil {
		t.Fatal(err)
	}

	rt := &secFakeRuntime{}
	mgr, err := sessions.NewManager(cStore, rt, sessions.Options{Secrets: secStore})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := mgr.Start(ctx, sessions.StartRequest{ClientID: "client-a"})
	if err != nil {
		t.Fatal(err)
	}
	if rt.lastEnv["API_TOKEN"] != secretA {
		t.Fatalf("session env API_TOKEN = %q, want %q", rt.lastEnv["API_TOKEN"], secretA)
	}
	if _, leaked := rt.lastEnv["ONLY_B"]; leaked {
		t.Fatal("client-b secret leaked into client-a session env")
	}

	if _, err := mgr.Start(ctx, sessions.StartRequest{ClientID: "client-b"}); err != nil {
		t.Fatal(err)
	}
	if rt.lastEnv["API_TOKEN"] != secretB || rt.lastEnv["API_TOKEN"] == secretA {
		t.Fatalf("client-b session env API_TOKEN = %q, want %q", rt.lastEnv["API_TOKEN"], secretB)
	}

	// Verify fail-closed when Secrets store is nil or a declared secret is missing.
	mgrNoSec, err := sessions.NewManager(cStore, rt, sessions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgrNoSec.Start(ctx, sessions.StartRequest{ClientID: "client-a"}); !errors.Is(err, clients.ErrSecretServiceUnavailable) {
		t.Fatalf("nil secret store Start = %v, want ErrSecretServiceUnavailable", err)
	}
	rootM := filepath.Join(base, "client-missing")
	if err := os.MkdirAll(rootM, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := cStore.Create(clients.Profile{
		ID: "client-missing", Name: "client-missing", Root: rootM, DefaultHarness: clients.HarnessClaude,
		DefaultBaseImage: "alpine:3.20", Allowlist: clients.DefaultAllowlist(clients.HarnessClaude),
		SecretNames: []string{"MISSING_SECRET"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Start(ctx, sessions.StartRequest{ClientID: "client-missing"}); !errors.Is(err, clients.ErrSecretNotFound) {
		t.Fatalf("missing secret Start = %v, want ErrSecretNotFound", err)
	}

	aStore, err := audit.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aStore.Append(ctx, audit.Event{
		Kind: audit.KindSessionStart, ClientID: "client-a", SessionID: sess.ID,
		Summary: "session started", Details: map[string]any{"secret_names": recA.Profile.SecretNames, "api_token": secretA},
	}); err != nil {
		t.Fatal(err)
	}
	events, err := aStore.Query(ctx, audit.Filter{ClientID: "client-a"})
	if err != nil || len(events) != 1 {
		t.Fatalf("audit Query = %d events, err=%v", len(events), err)
	}
	if events[0].Details["api_token"] != "[REDACTED]" {
		t.Fatalf("audit api_token = %v, want [REDACTED]", events[0].Details["api_token"])
	}
	if err := aStore.Close(); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dataDir, audit.DBFileName)
	for _, path := range []string{
		filepath.Join(dataDir, "clients", "client-a.json"),
		filepath.Join(dataDir, "clients", "client-b.json"),
		dbPath,
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secretA) || strings.Contains(string(raw), secretB) {
			t.Fatalf("secret value leaked to %s", path)
		}
	}
	if walRaw, err := os.ReadFile(dbPath + "-wal"); err == nil {
		if strings.Contains(string(walRaw), secretA) || strings.Contains(string(walRaw), secretB) {
			t.Fatalf("secret value leaked to %s-wal", dbPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	sessJSON, _ := json.Marshal(sess)
	if strings.Contains(string(sessJSON), secretA) {
		t.Fatal("secret value leaked into Session struct")
	}

	// Real-engine container isolation check (skips only if engine unavailable).
	info, err := runtime.DiscoverEngine(ctx, runtime.DiscoverOptions{})
	if err != nil {
		t.Logf("skipping real-engine S-20 container subcheck: %v", err)
		return
	}
	cli, err := runtime.NewEngineClient(info)
	if err != nil {
		t.Fatalf("NewEngineClient: %v", err)
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	proxyImg := "acf-s20-egress:local"
	proxyName := "acf-s20-proxy"
	const img = "alpine:3.20"
	t.Cleanup(func() {
		_, _ = exec.Command("docker", "rm", "-f", proxyName).CombinedOutput()
		_, _ = exec.Command("docker", "rmi", "-f", proxyImg).CombinedOutput()
		for _, id := range []string{"s20-a", "s20-b"} {
			_ = cli.RemoveClientResources(context.Background(), id, runtime.RemoveOptions{IncludeLoginVolumes: true})
		}
	})
	if out, err := runCmd(t, "docker", "build", "-f", filepath.Join(repoRoot, "container/egress-proxy/Dockerfile"), "-t", proxyImg, repoRoot); err != nil {
		t.Fatalf("build egress proxy: %v\n%s", err, out)
	}
	_, _ = runCmd(t, "docker", "pull", img)
	rA, rB := filepath.Join(base, "s20-a"), filepath.Join(base, "s20-b")
	for _, d := range []string{rA, rB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ id, root string }{{"s20-a", rA}, {"s20-b", rB}} {
		if _, err := cStore.Create(clients.Profile{
			ID: tc.id, Name: tc.id, Root: tc.root, DefaultHarness: clients.HarnessClaude,
			DefaultBaseImage: img, Allowlist: clients.DefaultAllowlist(clients.HarnessClaude),
			SecretNames: []string{"API_TOKEN"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := secStore.Set(ctx, tc.id, "API_TOKEN", "real-"+tc.id+"-secret"); err != nil {
			t.Fatal(err)
		}
	}
	realMgr, err := sessions.NewManager(cStore, cli, sessions.Options{Secrets: secStore, EgressProxyImage: proxyImg, EgressProxyName: proxyName})
	if err != nil {
		t.Fatal(err)
	}
	sA, err := realMgr.Start(ctx, sessions.StartRequest{ClientID: "s20-a", Cmd: []string{"sleep", "60"}})
	if err != nil {
		t.Fatalf("start s20-a: %v", err)
	}
	defer func() { _ = realMgr.Stop(context.Background(), sA.ID) }()
	sB, err := realMgr.Start(ctx, sessions.StartRequest{ClientID: "s20-b", Cmd: []string{"sleep", "60"}})
	if err != nil {
		t.Fatalf("start s20-b: %v", err)
	}
	defer func() { _ = realMgr.Stop(context.Background(), sB.ID) }()

	outA, err := cli.ExecContainer(ctx, sA.ContainerID, []string{"printenv", "API_TOKEN"})
	if err != nil || strings.TrimSpace(outA.Stdout) != "real-s20-a-secret" {
		t.Fatalf("s20-a printenv API_TOKEN = %q err=%v", outA.Stdout, err)
	}
	outB, err := cli.ExecContainer(ctx, sB.ContainerID, []string{"printenv", "API_TOKEN"})
	if err != nil || strings.TrimSpace(outB.Stdout) != "real-s20-b-secret" {
		t.Fatalf("s20-b printenv API_TOKEN = %q err=%v", outB.Stdout, err)
	}
	imgInspect, _ := runCmd(t, "docker", "image", "inspect", img)
	if strings.Contains(imgInspect, "real-s20-a-secret") || strings.Contains(imgInspect, "real-s20-b-secret") {
		t.Fatal("secret leaked into image metadata")
	}
}
