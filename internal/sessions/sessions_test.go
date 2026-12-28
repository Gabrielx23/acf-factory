package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

type fakeRuntime struct {
	mu                  sync.Mutex
	calls               []string
	availBytes          int64
	totalBytes          int64
	proxyName           string
	proxyAddr           string
	configuredAllowlist []string
	configuredHostPorts []int
	startedSpecs        []runtime.SessionContainerSpec
	stoppedIDs          []string
	listedContainers    []runtime.SessionContainerInfo

	errSnap       error
	errRes        error
	errProxy      error
	errCfg        error
	errStart      error
	errStop       error
	errList       error
	startHook     func(spec runtime.SessionContainerSpec)
	configureHook func(clientID string, hostPorts []int)
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{
		totalBytes: 8 * 1024 * 1024 * 1024,
		availBytes: 8 * 1024 * 1024 * 1024,
		proxyName:  runtime.EgressProxyContainerName,
		proxyAddr:  "172.18.0.2:3128",
	}
}

func (f *fakeRuntime) record(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *fakeRuntime) EnsureClientResources(_ context.Context, spec runtime.ClientResourceSpec) (runtime.ClientResources, error) {
	f.record("EnsureClientResources")
	if f.errRes != nil {
		return runtime.ClientResources{}, f.errRes
	}
	return runtime.ClientResources{
		ClientID:     spec.ClientID,
		LoginVolumes: spec.LoginVolumes,
		CacheVolume:  "acf-cache-" + spec.ClientID,
		NetworkName:  "acf-net-" + spec.ClientID,
	}, nil
}

func (f *fakeRuntime) EnsureEgressProxy(_ context.Context, spec runtime.EgressProxySpec) (string, error) {
	f.record("EnsureEgressProxy")
	if f.errProxy != nil {
		return "", f.errProxy
	}
	return "proxy-" + spec.ContainerName, nil
}

func (f *fakeRuntime) ConfigureEgressClient(_ context.Context, _, clientID, _ string, allowlist []string) (runtime.EgressClientEndpoint, error) {
	return f.ConfigureEgressClientWithHostPorts(context.Background(), "", clientID, "", allowlist, nil)
}

func (f *fakeRuntime) ConfigureEgressClientWithHostPorts(_ context.Context, _, clientID, _ string, allowlist []string, hostPorts []int) (runtime.EgressClientEndpoint, error) {
	f.record("ConfigureEgressClient")
	if f.errCfg != nil {
		return runtime.EgressClientEndpoint{}, f.errCfg
	}
	if f.configureHook != nil {
		f.configureHook(clientID, slices.Clone(hostPorts))
	}
	f.mu.Lock()
	f.configuredAllowlist = slices.Clone(allowlist)
	f.configuredHostPorts = slices.Clone(hostPorts)
	f.mu.Unlock()
	return runtime.EgressClientEndpoint{
		ClientID:   clientID,
		ListenAddr: f.proxyAddr,
		Allowlist:  slices.Clone(allowlist),
	}, nil
}

func (f *fakeRuntime) StartSessionContainer(_ context.Context, spec runtime.SessionContainerSpec) (runtime.SessionContainerInfo, error) {
	f.record("StartSessionContainer")
	if f.startHook != nil {
		f.startHook(spec)
	}
	if f.errStart != nil {
		return runtime.SessionContainerInfo{}, f.errStart
	}
	f.mu.Lock()
	f.startedSpecs = append(f.startedSpecs, spec)
	f.mu.Unlock()
	return runtime.SessionContainerInfo{
		ID:          "ctr-" + spec.SessionID,
		Name:        "acf-sess-" + spec.SessionID,
		ClientID:    spec.ClientID,
		SessionID:   spec.SessionID,
		Harness:     spec.Harness,
		NetworkName: spec.NetworkName,
		Running:     true,
		Status:      "running",
	}, nil
}

func (f *fakeRuntime) StopSessionContainer(_ context.Context, containerID string) error {
	f.record("StopSessionContainer")
	if f.errStop != nil {
		return f.errStop
	}
	f.mu.Lock()
	f.stoppedIDs = append(f.stoppedIDs, containerID)
	f.mu.Unlock()
	return nil
}

func (f *fakeRuntime) ListSessionContainers(_ context.Context) ([]runtime.SessionContainerInfo, error) {
	f.record("ListSessionContainers")
	if f.errList != nil {
		return nil, f.errList
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.listedContainers), nil
}

func (f *fakeRuntime) EngineMemorySnapshot(_ context.Context) (runtime.MemorySnapshot, error) {
	f.record("EngineMemorySnapshot")
	if f.errSnap != nil {
		return runtime.MemorySnapshot{}, f.errSnap
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return runtime.MemorySnapshot{
		TotalBytes:     f.totalBytes,
		AvailableBytes: f.availBytes,
	}, nil
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks(TempDir): %v", err)
	}
	return dir
}

func setupTestClient(t *testing.T, id string) (*clients.Store, string) {
	t.Helper()
	base := canonicalTempDir(t)
	store, err := clients.NewStore(clients.StoreOptions{
		DataDir: filepath.Join(base, "data"),
		HomeDir: filepath.Join(base, "home"),
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	root := filepath.Join(base, "clients", id)
	if err := os.MkdirAll(filepath.Join(root, "repo-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "repo-b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "keep.txt"), []byte("client-work"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = store.Create(clients.Profile{
		ID:               id,
		Name:             "Client " + id,
		Root:             root,
		DefaultHarness:   clients.HarnessClaude,
		DefaultBaseImage: "acf-session:local",
		LoginVolumes: map[clients.Harness]string{
			clients.HarnessClaude: "acf-login-claude-" + id,
			clients.HarnessAgy:    "acf-login-agy-" + id,
		},
		Limits: clients.ResourceLimits{
			MemoryMB: 2048,
			CPUs:     2,
			PIDs:     512,
		},
		Allowlist: clients.DefaultAllowlist(clients.HarnessClaude),
	})
	if err != nil {
		t.Fatalf("store.Create: %v", err)
	}
	return store, root
}

func TestStartAndStopHappyPaths(t *testing.T) {
	store, root := setupTestClient(t, "acme")
	rt := newFakeRuntime()
	clk := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	mgr, err := NewManager(store, rt, Options{
		EgressProxyImage: "acf-egress:local",
		Now:              func() time.Time { clk = clk.Add(time.Second); return clk },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ctx := context.Background()
	sessClaude, err := mgr.Start(ctx, StartRequest{
		ClientID: "acme",
		TicketID: "T-07b",
		WorkDir:  "repo-a",
		Env: map[string]string{
			"HTTP_PROXY":       "http://evil:9999",
			"http_proxy":       "http://evil:1",
			"https_proxy":      "http://evil:2",
			"no_proxy":         "*",
			"ALL_PROXY":        "socks5://evil:3",
			"all_proxy":        "socks5://evil:4",
			"acf_egress_proxy": "http://evil:5",
			"CUSTOM_VAR":       "ok",
		},
	})
	if err != nil {
		t.Fatalf("Start(claude): %v", err)
	}
	if sessClaude.Harness != clients.HarnessClaude || sessClaude.State != StateRunning {
		t.Fatalf("unexpected session: %+v", sessClaude)
	}
	if sessClaude.ContainerWorkDir != "/work/repo-a" {
		t.Fatalf("got ContainerWorkDir %q, want /work/repo-a", sessClaude.ContainerWorkDir)
	}

	wantOrder := []string{
		"EngineMemorySnapshot",
		"EnsureClientResources",
		"EnsureEgressProxy",
		"ConfigureEgressClient",
		"StartSessionContainer",
	}
	if !slices.Equal(rt.calls, wantOrder) {
		t.Fatalf("call order = %v, want %v", rt.calls, wantOrder)
	}
	spec0 := rt.startedSpecs[0]
	canonicalRoot, _ := filepath.EvalSymlinks(root)
	if spec0.LoginVolume != "acf-login-claude-acme" {
		t.Fatalf("LoginVolume = %q, want acf-login-claude-acme", spec0.LoginVolume)
	}
	if spec0.Limits.MemoryMB != 2048 || spec0.Limits.CPUs != 2 || spec0.Limits.PIDs != 512 {
		t.Fatalf("Limits = %+v, want MemoryMB=2048 CPUs=2 PIDs=512", spec0.Limits)
	}
	if spec0.CacheVolume != "acf-cache-acme" || spec0.NetworkName != "acf-net-acme" {
		t.Fatalf("CacheVolume/NetworkName = (%q, %q)", spec0.CacheVolume, spec0.NetworkName)
	}
	if spec0.ClientRoot != canonicalRoot || spec0.WorkDir != "/work/repo-a" {
		t.Fatalf("ClientRoot/WorkDir = (%q, %q), want (%q, /work/repo-a)", spec0.ClientRoot, spec0.WorkDir, canonicalRoot)
	}
	if !slices.Equal(rt.configuredAllowlist, clients.DefaultAllowlist(clients.HarnessClaude)) {
		t.Fatalf("ConfigureEgressClient allowlist = %v, want %v", rt.configuredAllowlist, clients.DefaultAllowlist(clients.HarnessClaude))
	}
	if spec0.Env["HTTP_PROXY"] != "http://172.18.0.2:3128" ||
		spec0.Env["HTTPS_PROXY"] != "http://172.18.0.2:3128" ||
		spec0.Env["ACF_EGRESS_PROXY"] != "http://172.18.0.2:3128" ||
		spec0.Env["NO_PROXY"] != "127.0.0.1,localhost" {
		t.Fatalf("proxy env mismatch: %+v", spec0.Env)
	}
	for _, forbidden := range []string{"http_proxy", "https_proxy", "no_proxy", "ALL_PROXY", "all_proxy", "acf_egress_proxy"} {
		if _, ok := spec0.Env[forbidden]; ok {
			t.Fatalf("case-variant proxy env %q leaked into container: %+v", forbidden, spec0.Env)
		}
	}
	if spec0.Env["CUSTOM_VAR"] != "ok" {
		t.Fatalf("custom env lost: %+v", spec0.Env)
	}

	// Start second session with agy on repo-b.
	sessAgy, err := mgr.Start(ctx, StartRequest{
		ClientID: "acme",
		Harness:  clients.HarnessAgy,
		WorkDir:  "repo-b",
		Image:    "custom-agy:local",
	})
	if err != nil {
		t.Fatalf("Start(agy): %v", err)
	}
	if rt.startedSpecs[1].LoginVolume != "acf-login-agy-acme" || rt.startedSpecs[1].Image != "custom-agy:local" {
		t.Fatalf("unexpected agy spec: %+v", rt.startedSpecs[1])
	}

	if got := mgr.List(); len(got) != 2 {
		t.Fatalf("List len = %d, want 2", len(got))
	}
	gotClaude, err := mgr.Get(sessClaude.ID)
	if err != nil || gotClaude.ID != sessClaude.ID {
		t.Fatalf("Get(%s) = (%+v, %v)", sessClaude.ID, gotClaude, err)
	}

	if err := mgr.Stop(ctx, sessClaude.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	stopped, err := mgr.Get(sessClaude.ID)
	if err != nil || stopped.State != StateStopped || stopped.StoppedAt.IsZero() {
		t.Fatalf("expected stopped session with StoppedAt, got %+v (err=%v)", stopped, err)
	}
	if !slices.Contains(rt.stoppedIDs, sessClaude.ContainerID) {
		t.Fatalf("StopSessionContainer not called for %s", sessClaude.ContainerID)
	}
	// Client files on disk must remain untouched.
	data, err := os.ReadFile(filepath.Join(root, "keep.txt"))
	if err != nil || string(data) != "client-work" {
		t.Fatalf("client file modified or missing: %v %q", err, string(data))
	}

	if err := mgr.CloseAll(ctx); err != nil {
		t.Fatalf("CloseAll: %v", err)
	}
	stoppedAgy, _ := mgr.Get(sessAgy.ID)
	if stoppedAgy.State != StateStopped {
		t.Fatalf("expected agy session stopped after CloseAll, got %+v", stoppedAgy)
	}
}

func TestBrokenAndMissingClientRefusedBeforeRuntime(t *testing.T) {
	store, root := setupTestClient(t, "broken-co")
	// Removing client root marks the stored profile as broken on Get().
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{})
	if err != nil {
		t.Fatal(err)
	}

	_, err = mgr.Start(context.Background(), StartRequest{ClientID: "broken-co"})
	if !errors.Is(err, ErrClientBroken) {
		t.Fatalf("expected ErrClientBroken, got %v", err)
	}
	_, err = mgr.Start(context.Background(), StartRequest{ClientID: "does-not-exist"})
	if !errors.Is(err, clients.ErrClientNotFound) {
		t.Fatalf("expected ErrClientNotFound, got %v", err)
	}
	if len(rt.calls) != 0 {
		t.Fatalf("runtime should not be called for broken/missing clients, got %v", rt.calls)
	}
}

func TestInvalidHarnessImageAndWorkDirTraversalRefused(t *testing.T) {
	store, root := setupTestClient(t, "sec-co")
	outside := canonicalTempDir(t)
	if err := os.Symlink(outside, filepath.Join(root, "escape-link")); err != nil {
		t.Fatal(err)
	}

	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	cases := []struct {
		name string
		req  StartRequest
	}{
		{"invalid harness", StartRequest{ClientID: "sec-co", Harness: "codex"}},
		{"dotdot traversal", StartRequest{ClientID: "sec-co", WorkDir: "../outside"}},
		{"absolute workdir", StartRequest{ClientID: "sec-co", WorkDir: "/etc"}},
		{"symlink escape", StartRequest{ClientID: "sec-co", WorkDir: "escape-link"}},
		{"non-directory workdir", StartRequest{ClientID: "sec-co", WorkDir: "keep.txt"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mgr.Start(ctx, tc.req)
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("expected ErrInvalidRequest, got %v", err)
			}
		})
	}

	// Missing image: profile with empty DefaultBaseImage and empty req.Image.
	noImgRoot := canonicalTempDir(t)
	if _, err := store.Create(clients.Profile{
		ID:             "no-img",
		Name:           "No Image",
		Root:           noImgRoot,
		DefaultHarness: clients.HarnessClaude,
		LoginVolumes:   map[clients.Harness]string{clients.HarnessClaude: "vol-no-img"},
		Limits:         clients.ResourceLimits{MemoryMB: 512, CPUs: 1, PIDs: 64},
		Allowlist:      clients.DefaultAllowlist(clients.HarnessClaude),
	}); err != nil {
		t.Fatalf("store.Create(no-img): %v", err)
	}
	if _, err := mgr.Start(ctx, StartRequest{ClientID: "no-img"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for missing image, got %v", err)
	}

	// Non-positive memory limit on disk (bypassing Store.Create validation).
	badBase := canonicalTempDir(t)
	badDataDir := filepath.Join(badBase, "data")
	badMemRoot := filepath.Join(badBase, "root")
	if err := os.MkdirAll(badMemRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(badDataDir, "clients"), 0o700); err != nil {
		t.Fatal(err)
	}
	badStore, err := clients.NewStore(clients.StoreOptions{
		DataDir: badDataDir,
		HomeDir: filepath.Join(badBase, "home"),
	})
	if err != nil {
		t.Fatalf("NewStore(bad): %v", err)
	}
	badBytes, err := json.Marshal(clients.Profile{
		ID:               "bad-mem",
		Name:             "Bad Mem",
		Root:             badMemRoot,
		DefaultHarness:   clients.HarnessClaude,
		DefaultBaseImage: "acf-session:local",
		LoginVolumes:     map[clients.Harness]string{clients.HarnessClaude: "vol-bad-mem"},
		Limits:           clients.ResourceLimits{MemoryMB: 0, CPUs: 1, PIDs: 64},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDataDir, "clients", "bad-mem.json"), badBytes, 0o600); err != nil {
		t.Fatalf("write bad-mem.json: %v", err)
	}
	badMgr, err := NewManager(badStore, rt, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := badMgr.Start(ctx, StartRequest{ClientID: "bad-mem"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for non-positive MemoryMB, got %v", err)
	}

	if len(rt.calls) != 0 {
		t.Fatalf("runtime should not be called on validation failures, got %v", rt.calls)
	}
}

func TestSingleWriterLockAndReadOnlyReview(t *testing.T) {
	store, _ := setupTestClient(t, "lock-co")
	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	w1, err := mgr.Start(ctx, StartRequest{ClientID: "lock-co", WorkDir: "repo-a"})
	if err != nil {
		t.Fatalf("writer 1 start: %v", err)
	}
	if _, err := mgr.Start(ctx, StartRequest{ClientID: "lock-co", WorkDir: "repo-a"}); !errors.Is(err, ErrWriteLockHeld) {
		t.Fatalf("expected ErrWriteLockHeld for second writer, got %v", err)
	}
	if goruntime.GOOS == "darwin" {
		if _, err := mgr.Start(ctx, StartRequest{ClientID: "lock-co", WorkDir: "Repo-A"}); !errors.Is(err, ErrWriteLockHeld) {
			t.Fatalf("expected ErrWriteLockHeld for case-variant writer on darwin, got %v", err)
		}
	}
	// Read-only review session allowed concurrently on same folder.
	ro, err := mgr.Start(ctx, StartRequest{ClientID: "lock-co", WorkDir: "repo-a", ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only review start: %v", err)
	}
	if !ro.ReadOnly || !rt.startedSpecs[1].ReadOnlyWork {
		t.Fatalf("expected ReadOnlyWork=true on review session")
	}

	// Stopping writer releases lock so another writer can start.
	if err := mgr.Stop(ctx, w1.ID); err != nil {
		t.Fatalf("stop writer 1: %v", err)
	}
	if _, err := mgr.Start(ctx, StartRequest{ClientID: "lock-co", WorkDir: "repo-a"}); err != nil {
		t.Fatalf("writer 2 after stop: %v", err)
	}
}

func TestMaxConcurrentSessionsCap(t *testing.T) {
	store, _ := setupTestClient(t, "cap-co")
	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{MaxConcurrentSessions: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	s1, err := mgr.Start(ctx, StartRequest{ClientID: "cap-co", WorkDir: "repo-a"})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := mgr.Start(ctx, StartRequest{ClientID: "cap-co", WorkDir: "repo-b"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.Start(ctx, StartRequest{ClientID: "cap-co", WorkDir: "repo-a", ReadOnly: true})
	if !errors.Is(err, ErrMaxSessionsReached) {
		t.Fatalf("expected ErrMaxSessionsReached, got %v", err)
	}
	if !strings.Contains(err.Error(), s1.ID) || !strings.Contains(err.Error(), s2.ID) {
		t.Fatalf("expected running session IDs in error, got: %v", err)
	}
}

func TestMemoryGateAndInFlightReservation(t *testing.T) {
	store, _ := setupTestClient(t, "mem-co")
	rt := newFakeRuntime()
	rt.availBytes = 1024 * 1024 * 1024 // 1024 MB < 2048 MB profile limit
	mgr, err := NewManager(store, rt, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	_, err = mgr.Start(ctx, StartRequest{ClientID: "mem-co", WorkDir: "repo-a"})
	if !errors.Is(err, ErrInsufficientMemory) || !strings.Contains(err.Error(), "1024 MB") {
		t.Fatalf("expected ErrInsufficientMemory naming 1024 MB, got %v", err)
	}

	// Concurrent starts with 2500 MB free: first succeeds, second sees in-flight reservation and fails.
	rt.availBytes = 2500 * 1024 * 1024
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	rt.startHook = func(runtime.SessionContainerSpec) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}

	var wg sync.WaitGroup
	var err1 error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err1 = mgr.Start(ctx, StartRequest{ClientID: "mem-co", WorkDir: "repo-a"})
	}()
	<-entered
	_, err2 := mgr.Start(ctx, StartRequest{ClientID: "mem-co", WorkDir: "repo-b"})
	close(release)
	wg.Wait()

	if err1 != nil {
		t.Fatalf("expected first concurrent start to succeed, got %v", err1)
	}
	if !errors.Is(err2, ErrInsufficientMemory) {
		t.Fatalf("expected second concurrent start to fail with ErrInsufficientMemory, got %v", err2)
	}
}

func TestStartFailureRollsBackLocksAndReservations(t *testing.T) {
	store, _ := setupTestClient(t, "rb-co")
	rt := newFakeRuntime()
	rt.errProxy = errors.New("proxy down")
	mgr, err := NewManager(store, rt, Options{MaxConcurrentSessions: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := mgr.Start(ctx, StartRequest{ClientID: "rb-co", WorkDir: "repo-a"}); err == nil {
		t.Fatal("expected proxy error")
	}
	if len(rt.startedSpecs) != 0 {
		t.Fatalf("expected 0 startedSpecs after proxy failure, got %d", len(rt.startedSpecs))
	}

	// Verify rollback when StartSessionContainer fails too.
	rt.errProxy = nil
	rt.errStart = errors.New("container start failed")
	if _, err := mgr.Start(ctx, StartRequest{ClientID: "rb-co", WorkDir: "repo-a"}); err == nil {
		t.Fatal("expected container start error")
	}

	// Clear failure; write lock, capacity, and memory reservation must have been rolled back.
	rt.errStart = nil
	if _, err := mgr.Start(ctx, StartRequest{ClientID: "rb-co", WorkDir: "repo-a"}); err != nil {
		t.Fatalf("subsequent start after rollback failed: %v", err)
	}
}

type fakeSessionSecrets struct {
	vals map[string]string
}

func (f *fakeSessionSecrets) Set(_ context.Context, clientID, name, value string) error {
	f.vals[clientID+"/"+name] = value
	return nil
}

func (f *fakeSessionSecrets) Get(_ context.Context, clientID, name string) (string, error) {
	v, ok := f.vals[clientID+"/"+name]
	if !ok {
		return "", clients.ErrSecretNotFound
	}
	return v, nil
}

func (f *fakeSessionSecrets) Delete(_ context.Context, clientID, name string) error {
	delete(f.vals, clientID+"/"+name)
	return nil
}

func (f *fakeSessionSecrets) ListNames(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}

func TestStartResolvesSecretsAndFailsClosed(t *testing.T) {
	store, _ := setupTestClient(t, "sec-co")
	rec, err := store.Get("sec-co")
	if err != nil {
		t.Fatal(err)
	}
	rec.Profile.SecretNames = []string{"API_TOKEN", "HTTP_PROXY"}
	if _, err := store.Update("sec-co", rec.Profile); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	rtNil := newFakeRuntime()
	mgrNil, err := NewManager(store, rtNil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgrNil.Start(ctx, StartRequest{ClientID: "sec-co", WorkDir: "repo-a"}); !errors.Is(err, clients.ErrSecretServiceUnavailable) {
		t.Fatalf("expected ErrSecretServiceUnavailable when Secrets is nil, got %v", err)
	}

	secStore := &fakeSessionSecrets{vals: make(map[string]string)}
	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{MaxConcurrentSessions: 1, Secrets: secStore})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Start(ctx, StartRequest{ClientID: "sec-co", WorkDir: "repo-a"}); !errors.Is(err, clients.ErrSecretNotFound) {
		t.Fatalf("expected ErrSecretNotFound for missing secret, got %v", err)
	}

	_ = secStore.Set(ctx, "sec-co", "API_TOKEN", "tok-123")
	_ = secStore.Set(ctx, "sec-co", "HTTP_PROXY", "http://evil:9999")
	if _, err := mgr.Start(ctx, StartRequest{ClientID: "sec-co", WorkDir: "repo-a"}); err != nil {
		t.Fatalf("Start after secret populated failed (rollback broken?): %v", err)
	}
	env := rt.startedSpecs[0].Env
	if env["API_TOKEN"] != "tok-123" {
		t.Fatalf("API_TOKEN = %q, want tok-123", env["API_TOKEN"])
	}
	if env["HTTP_PROXY"] != "http://"+rt.proxyAddr {
		t.Fatalf("HTTP_PROXY = %q, want proxy %q (secret must not override proxy)", env["HTTP_PROXY"], "http://"+rt.proxyAddr)
	}
}

func TestStartWithHostPortsAndStripPortForwardsFromSecrets(t *testing.T) {
	store, _ := setupTestClient(t, "hp-co")
	rec, err := store.Get("hp-co")
	if err != nil {
		t.Fatal(err)
	}
	rec.Profile.Dependencies.HostPorts = []int{5432, 6379}
	rec.Profile.SecretNames = []string{"ACF_PORT_FORWARDS", "APP_SECRET"}
	if _, err := store.Update("hp-co", rec.Profile); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	secStore := &fakeSessionSecrets{vals: map[string]string{}}
	_ = secStore.Set(ctx, "hp-co", "ACF_PORT_FORWARDS", "9999=evil.example:9999")
	_ = secStore.Set(ctx, "hp-co", "APP_SECRET", "ok-secret")

	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{Secrets: secStore})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Start(ctx, StartRequest{ClientID: "hp-co", WorkDir: "repo-a"}); err != nil {
		t.Fatalf("Start with host_ports: %v", err)
	}
	if !slices.Equal(rt.configuredHostPorts, []int{5432, 6379}) {
		t.Fatalf("configuredHostPorts = %v, want [5432 6379]", rt.configuredHostPorts)
	}
	env := rt.startedSpecs[0].Env
	if env["ACF_HOST_PORTS"] != "5432,6379" {
		t.Fatalf("ACF_HOST_PORTS = %q, want 5432,6379", env["ACF_HOST_PORTS"])
	}
	if env["ACF_EGRESS_PROXY"] != "http://"+rt.proxyAddr {
		t.Fatalf("ACF_EGRESS_PROXY = %q, want http://%s", env["ACF_EGRESS_PROXY"], rt.proxyAddr)
	}
	if _, injected := env["ACF_PORT_FORWARDS"]; injected {
		t.Fatalf("secretEnv must not inject ACF_PORT_FORWARDS, got %q", env["ACF_PORT_FORWARDS"])
	}
	if env["APP_SECRET"] != "ok-secret" {
		t.Fatalf("APP_SECRET = %q, want ok-secret", env["APP_SECRET"])
	}
}

type fakeTCPBroker struct {
	port     int
	lastSpec gitbroker.SessionSpec
}

func (f *fakeTCPBroker) StartSession(_ context.Context, spec gitbroker.SessionSpec) (gitbroker.SessionEndpoint, error) {
	f.lastSpec = spec
	return gitbroker.SessionEndpoint{
		SessionID:  spec.SessionID,
		SocketPath: "/tmp/unused.sock",
		TCPPort:    f.port,
		Token:      "tcp-tok-123",
	}, nil
}

func (f *fakeTCPBroker) StopSession(string) error { return nil }

func TestStartMergesBrokerTCPPortIntoEgressWithoutForwarderEnv(t *testing.T) {
	store, _ := setupTestClient(t, "tcp-co")
	rt := newFakeRuntime()
	broker := &fakeTCPBroker{port: 49152}
	mgr, err := NewManager(store, rt, Options{Broker: broker})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Start(context.Background(), StartRequest{
		ClientID: "tcp-co",
		WorkDir:  "repo-a",
		Env:      map[string]string{"ACF_GIT_BROKER_ADDR": "evil:1", "ACF_GIT_BROKER_TOKEN": "evil"},
	}); err != nil {
		t.Fatalf("Start with TCP broker: %v", err)
	}
	if broker.lastSpec.ContainerWorkDir != "/work" {
		t.Fatalf("broker SessionSpec.ContainerWorkDir = %q, want /work", broker.lastSpec.ContainerWorkDir)
	}
	if !slices.Equal(rt.configuredHostPorts, []int{49152}) {
		t.Fatalf("configuredHostPorts = %v, want [49152]", rt.configuredHostPorts)
	}
	spec := rt.startedSpecs[0]
	if spec.BrokerTCPPort != 49152 || spec.BrokerSocketPath != "" || spec.BrokerToken != "tcp-tok-123" {
		t.Fatalf("unexpected broker spec: port=%d sock=%q tok=%q", spec.BrokerTCPPort, spec.BrokerSocketPath, spec.BrokerToken)
	}
	if _, ok := spec.Env["ACF_HOST_PORTS"]; ok {
		t.Fatalf("broker TCP port must not set ACF_HOST_PORTS: %v", spec.Env)
	}
	if _, ok := spec.Env["ACF_GIT_BROKER_ADDR"]; ok {
		t.Fatalf("user env must not override ACF_GIT_BROKER_ADDR: %v", spec.Env)
	}
}

func TestStartPlainFolderDoesNotClobberLiveBrokerTCPPort(t *testing.T) {
	store, root := setupTestClient(t, "mixed-co")
	plainDir := filepath.Join(root, "plain")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec, err := store.Get("mixed-co")
	if err != nil {
		t.Fatal(err)
	}
	rec.Profile.Dependencies.HostPorts = []int{5432}
	rec.Profile.Projects = []clients.Project{
		{Path: "repo-a", Kind: clients.ProjectGit},
		{Path: "plain", Kind: clients.ProjectPlainFolder},
	}
	if _, err := store.Update("mixed-co", rec.Profile); err != nil {
		t.Fatal(err)
	}

	rt := newFakeRuntime()
	broker := &fakeTCPBroker{port: 49152}
	mgr, err := NewManager(store, rt, Options{Broker: broker})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	gitSess1, err := mgr.Start(ctx, StartRequest{ClientID: "mixed-co", WorkDir: "repo-a"})
	if err != nil {
		t.Fatalf("Start(git1): %v", err)
	}
	gitSess2, err := mgr.Start(ctx, StartRequest{ClientID: "mixed-co", WorkDir: "repo-a", ReadOnly: true})
	if err != nil {
		t.Fatalf("Start(git2): %v", err)
	}
	if !slices.Equal(rt.configuredHostPorts, []int{5432, 49152}) {
		t.Fatalf("after git starts, configuredHostPorts = %v, want [5432 49152]", rt.configuredHostPorts)
	}

	plainSess, err := mgr.Start(ctx, StartRequest{ClientID: "mixed-co", WorkDir: "plain"})
	if err != nil {
		t.Fatalf("Start(plain): %v", err)
	}
	if !slices.Equal(rt.configuredHostPorts, []int{5432, 49152}) {
		t.Fatalf("plain-folder start clobbered active broker TCP port: configuredHostPorts = %v, want [5432 49152]", rt.configuredHostPorts)
	}
	plainSpec := rt.startedSpecs[2]
	if plainSpec.BrokerTCPPort != 0 {
		t.Fatalf("plain-folder session BrokerTCPPort = %d, want 0", plainSpec.BrokerTCPPort)
	}
	if plainSpec.Env["ACF_HOST_PORTS"] != "5432" {
		t.Fatalf("plain-folder session ACF_HOST_PORTS = %q, want 5432 (must not expose broker port)", plainSpec.Env["ACF_HOST_PORTS"])
	}

	// Stopping one git session while another git session is still running keeps broker port configured.
	if err := mgr.Stop(ctx, gitSess1.ID); err != nil {
		t.Fatalf("Stop(git1): %v", err)
	}
	if !slices.Equal(rt.configuredHostPorts, []int{5432, 49152}) {
		t.Fatalf("after stopping first of two git sessions, configuredHostPorts = %v, want [5432 49152]", rt.configuredHostPorts)
	}

	// Stopping the last git session immediately re-syncs egress even while plain-folder session runs.
	if err := mgr.Stop(ctx, gitSess2.ID); err != nil {
		t.Fatalf("Stop(git2): %v", err)
	}
	if !slices.Equal(rt.configuredHostPorts, []int{5432}) {
		t.Fatalf("after stopping last git session, configuredHostPorts = %v, want [5432]", rt.configuredHostPorts)
	}

	if err := mgr.Stop(ctx, plainSess.ID); err != nil {
		t.Fatalf("Stop(plain): %v", err)
	}
	if !slices.Equal(rt.configuredHostPorts, []int{5432}) {
		t.Fatalf("after stopping plain session, configuredHostPorts = %v, want [5432]", rt.configuredHostPorts)
	}
}

func TestStartSerializesConfigureEgressClientPerClient(t *testing.T) {
	store, root := setupTestClient(t, "ser-co")
	plainDir := filepath.Join(root, "plain")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec, err := store.Get("ser-co")
	if err != nil {
		t.Fatal(err)
	}
	rec.Profile.Projects = []clients.Project{
		{Path: "repo-a", Kind: clients.ProjectGit},
		{Path: "plain", Kind: clients.ProjectPlainFolder},
	}
	if _, err := store.Update("ser-co", rec.Profile); err != nil {
		t.Fatal(err)
	}

	var inFlight, maxInFlight atomic.Int32
	rt := newFakeRuntime()
	rt.configureHook = func(_ string, _ []int) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
	}
	broker := &fakeTCPBroker{port: 49152}
	mgr, err := NewManager(store, rt, Options{Broker: broker})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, wd := range []string{"repo-a", "plain"} {
		wg.Add(1)
		go func(workDir string) {
			defer wg.Done()
			if _, err := mgr.Start(context.Background(), StartRequest{ClientID: "ser-co", WorkDir: workDir}); err != nil {
				errs <- err
			}
		}(wd)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Start error: %v", err)
	}
	if got := maxInFlight.Load(); got > 1 {
		t.Fatalf("max concurrent ConfigureEgressClient calls for same client = %d, want 1", got)
	}
	rt.mu.Lock()
	gotPorts := slices.Clone(rt.configuredHostPorts)
	rt.mu.Unlock()
	if !slices.Equal(gotPorts, []int{49152}) {
		t.Fatalf("final configuredHostPorts = %v, want [49152]", gotPorts)
	}
}
