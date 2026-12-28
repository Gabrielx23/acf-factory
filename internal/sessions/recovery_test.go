package sessions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

func TestRecoveryPersistenceAcrossRestart(t *testing.T) {
	ctx := context.Background()
	store, root := setupTestClient(t, "client-a")
	dataDir := filepath.Join(t.TempDir(), "factory-data")
	rt := newFakeRuntime()

	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	mgr, err := NewManager(store, rt, Options{
		DataDir: dataDir,
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}

	subDir := filepath.Join(root, "wt-1")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	runningSess, err := mgr.Start(ctx, StartRequest{
		ClientID: "client-a",
		Harness:  clients.HarnessClaude,
		TicketID: "T-19",
		WorkDir:  "wt-1",
	})
	if err != nil {
		t.Fatalf("Start(running) error = %v", err)
	}

	stoppedSess, err := mgr.Start(ctx, StartRequest{
		ClientID: "client-a",
		Harness:  clients.HarnessAgy,
		TicketID: "T-18",
		ReadOnly: true,
	})
	if err != nil {
		t.Fatalf("Start(stopped) error = %v", err)
	}
	if err := mgr.Stop(ctx, stoppedSess.ID); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	if _, err := os.Stat(filepath.Join(dataDir, audit.DBFileName)); err != nil {
		t.Fatalf("expected factory.db in %s: %v", dataDir, err)
	}

	restarted, err := NewManager(store, newFakeRuntime(), Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager(restarted) error = %v", err)
	}
	defer func() { _ = restarted.Close() }()

	gotRunning, err := restarted.Get(runningSess.ID)
	if err != nil {
		t.Fatalf("Get(running) error = %v", err)
	}
	if gotRunning.State != StateRunning || gotRunning.ClientID != "client-a" || gotRunning.TicketID != "T-19" || gotRunning.ContainerWorkDir != "/work/wt-1" {
		t.Fatalf("persisted running session mismatch: %+v", gotRunning)
	}

	gotStopped, err := restarted.Get(stoppedSess.ID)
	if err != nil {
		t.Fatalf("Get(stopped) error = %v", err)
	}
	if gotStopped.State != StateStopped || !gotStopped.ReadOnly || gotStopped.StoppedAt.IsZero() {
		t.Fatalf("persisted stopped session mismatch: %+v", gotStopped)
	}
}

func TestRecoverOrphansAndLostSessions(t *testing.T) {
	ctx := context.Background()
	store, root := setupTestClient(t, "client-a")
	for _, sub := range []string{"wt-gone", "wt-exited", "wt-alive"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			t.Fatalf("MkdirAll(%s) error = %v", sub, err)
		}
	}

	dataDir := filepath.Join(t.TempDir(), "factory-data")
	auditStore, err := audit.Open(dataDir)
	if err != nil {
		t.Fatalf("audit.Open() error = %v", err)
	}
	defer func() { _ = auditStore.Close() }()

	rt1 := newFakeRuntime()
	mgr1, err := NewManager(store, rt1, Options{DataDir: dataDir, Audit: auditStore})
	if err != nil {
		t.Fatalf("NewManager(1) error = %v", err)
	}

	sessGone, err := mgr1.Start(ctx, StartRequest{ClientID: "client-a", WorkDir: "wt-gone"})
	if err != nil {
		t.Fatalf("Start(gone) error = %v", err)
	}
	sessExited, err := mgr1.Start(ctx, StartRequest{ClientID: "client-a", WorkDir: "wt-exited"})
	if err != nil {
		t.Fatalf("Start(exited) error = %v", err)
	}
	sessAlive, err := mgr1.Start(ctx, StartRequest{ClientID: "client-a", WorkDir: "wt-alive"})
	if err != nil {
		t.Fatalf("Start(alive) error = %v", err)
	}
	sessStopped, err := mgr1.Start(ctx, StartRequest{ClientID: "client-a", ReadOnly: true})
	if err != nil {
		t.Fatalf("Start(stopped) error = %v", err)
	}
	if err := mgr1.Stop(ctx, sessStopped.ID); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	_ = mgr1.Close()

	rt2 := newFakeRuntime()
	rt2.listedContainers = []runtime.SessionContainerInfo{
		{
			ID:        sessExited.ContainerID,
			SessionID: sessExited.ID,
			ClientID:  "client-a",
			Running:   false,
			Status:    "exited",
			Labels:    map[string]string{runtime.LabelManaged: "true", runtime.LabelKind: runtime.KindSession},
		},
		{
			ID:        sessStopped.ContainerID,
			SessionID: sessStopped.ID,
			ClientID:  "client-a",
			Running:   true,
			Status:    "running",
			Labels:    map[string]string{runtime.LabelManaged: "true", runtime.LabelKind: runtime.KindSession},
		},
		{
			ID:        "ctr-unknown-orphan",
			SessionID: "sess-unknown",
			ClientID:  "client-a",
			Running:   false,
			Status:    "exited",
			Labels:    map[string]string{runtime.LabelManaged: "true", runtime.LabelKind: runtime.KindSession},
		},
		{
			ID:        sessAlive.ContainerID,
			SessionID: sessAlive.ID,
			ClientID:  "client-a",
			Running:   true,
			Status:    "running",
			Labels:    map[string]string{runtime.LabelManaged: "true", runtime.LabelKind: runtime.KindSession},
		},
	}

	mgr2, err := NewManager(store, rt2, Options{DataDir: dataDir, Audit: auditStore})
	if err != nil {
		t.Fatalf("NewManager(2) error = %v", err)
	}
	defer func() { _ = mgr2.Close() }()

	report, err := mgr2.Recover(ctx)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}

	wantRemoved := []string{sessExited.ContainerID, sessAlive.ContainerID, sessStopped.ContainerID, "ctr-unknown-orphan"}
	slices.Sort(wantRemoved)
	if !slices.Equal(report.RemovedContainers, wantRemoved) {
		t.Fatalf("RemovedContainers = %v, want %v", report.RemovedContainers, wantRemoved)
	}

	// Because mgr2 is a fresh process with no live terminal/broker attachments,
	// even the surviving container for sessAlive is stopped and marked lost.
	wantLost := []string{sessGone.ID, sessExited.ID, sessAlive.ID}
	slices.Sort(wantLost)
	if !slices.Equal(report.LostSessions, wantLost) {
		t.Fatalf("LostSessions = %v, want %v", report.LostSessions, wantLost)
	}

	for _, id := range wantLost {
		got, err := mgr2.Get(id)
		if err != nil {
			t.Fatalf("Get(%s) error = %v", id, err)
		}
		if got.State != StateLost {
			t.Fatalf("session %s state = %q, want %q", id, got.State, StateLost)
		}
	}
	if gotStopped, _ := mgr2.Get(sessStopped.ID); gotStopped.State != StateStopped {
		t.Fatalf("stopped session state = %q, want %q", gotStopped.State, StateStopped)
	}

	// In-process live session MUST be kept running when Recover runs in the same Manager.
	liveSess, err := mgr2.Start(ctx, StartRequest{ClientID: "client-a", WorkDir: "wt-alive"})
	if err != nil {
		t.Fatalf("Start(liveSess) error = %v", err)
	}
	rt2.listedContainers = []runtime.SessionContainerInfo{
		{
			ID:        liveSess.ContainerID,
			SessionID: liveSess.ID,
			ClientID:  "client-a",
			Running:   true,
			Status:    "running",
			Labels:    map[string]string{runtime.LabelManaged: "true", runtime.LabelKind: runtime.KindSession},
		},
	}
	if _, err := mgr2.Recover(ctx); err != nil {
		t.Fatalf("Recover(in-process) error = %v", err)
	}
	if gotLive, _ := mgr2.Get(liveSess.ID); gotLive.State != StateRunning {
		t.Fatalf("in-process live session state = %q, want %q", gotLive.State, StateRunning)
	}

	events, err := auditStore.Query(ctx, audit.Filter{Kind: audit.KindSessionRecover})
	if err != nil {
		t.Fatalf("audit.Query() error = %v", err)
	}
	if len(events) != 1 || events[0].Details["action"] != "startup_recover" {
		t.Fatalf("expected 1 startup_recover audit event, got %+v", events)
	}
}

type orphanCleaningFakeRuntime struct {
	*fakeRuntime
	removedCtrs []string
	removedNets []string
	gotActive   map[string]bool
}

func (f *orphanCleaningFakeRuntime) CleanupOrphanSessionResources(_ context.Context, active map[string]bool) ([]string, []string, error) {
	f.gotActive = mapsCloneBool(active)
	return slices.Clone(f.removedCtrs), slices.Clone(f.removedNets), nil
}

func mapsCloneBool(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func TestRecoverCleansOrphanServiceComposeAndPrivateNetworks(t *testing.T) {
	ctx := context.Background()
	store, _ := setupTestClient(t, "client-a")
	dataDir := filepath.Join(t.TempDir(), "factory-data")
	auditStore, err := audit.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer auditStore.Close()

	rt := &orphanCleaningFakeRuntime{
		fakeRuntime: newFakeRuntime(),
		removedCtrs: []string{"svc-orphan-1", "cmp-orphan-1"},
		removedNets: []string{"acf-svc-net-client-a-dead"},
	}
	mgr, err := NewManager(store, rt, Options{DataDir: dataDir, Audit: auditStore})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	report, err := mgr.Recover(ctx)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if !slices.Equal(report.RemovedContainers, []string{"cmp-orphan-1", "svc-orphan-1"}) {
		t.Fatalf("RemovedContainers = %v, want [cmp-orphan-1 svc-orphan-1]", report.RemovedContainers)
	}
	if !slices.Equal(report.RemovedNetworks, []string{"acf-svc-net-client-a-dead"}) {
		t.Fatalf("RemovedNetworks = %v, want [acf-svc-net-client-a-dead]", report.RemovedNetworks)
	}
	if len(rt.gotActive) != 0 {
		t.Fatalf("expected empty active map, got %v", rt.gotActive)
	}
	events, err := auditStore.Query(ctx, audit.Filter{Kind: audit.KindSessionRecover})
	if err != nil || len(events) != 1 {
		t.Fatalf("expected 1 audit event for orphan network/container cleanup, got len=%d err=%v", len(events), err)
	}
}

func TestRecoverListErrorDoesNotMutateState(t *testing.T) {
	ctx := context.Background()
	store, _ := setupTestClient(t, "client-a")
	dataDir := filepath.Join(t.TempDir(), "factory-data")

	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	defer func() { _ = mgr.Close() }()

	sess, err := mgr.Start(ctx, StartRequest{ClientID: "client-a"})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	rt.errList = errors.New("engine unavailable")
	if _, err := mgr.Recover(ctx); err == nil {
		t.Fatal("Recover() expected error when ListSessionContainers fails")
	}
	got, _ := mgr.Get(sess.ID)
	if got.State != StateRunning {
		t.Fatalf("session state = %q, want %q after failed Recover", got.State, StateRunning)
	}
}

func TestRecoverPreservesWorkOnDisk(t *testing.T) {
	ctx := context.Background()
	store, root := setupTestClient(t, "client-a")
	worktreeDir := filepath.Join(root, "tickets", "t-19")
	if err := os.MkdirAll(worktreeDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	workFile := filepath.Join(worktreeDir, "main.go")
	if err := os.WriteFile(workFile, []byte("package main\n// uncommitted work\n"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	dataDir := filepath.Join(t.TempDir(), "factory-data")
	rt1 := newFakeRuntime()
	mgr1, err := NewManager(store, rt1, Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager(1) error = %v", err)
	}
	sess, err := mgr1.Start(ctx, StartRequest{
		ClientID: "client-a",
		WorkDir:  "tickets/t-19",
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	_ = mgr1.Close()

	rt2 := newFakeRuntime()
	rt2.listedContainers = []runtime.SessionContainerInfo{
		{
			ID:        sess.ContainerID,
			SessionID: sess.ID,
			ClientID:  "client-a",
			Running:   false,
			Status:    "exited",
		},
	}
	mgr2, err := NewManager(store, rt2, Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager(2) error = %v", err)
	}
	defer func() { _ = mgr2.Close() }()

	if _, err := mgr2.Recover(ctx); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}

	content, err := os.ReadFile(workFile)
	if err != nil {
		t.Fatalf("ReadFile(%s) error = %v", workFile, err)
	}
	if string(content) != "package main\n// uncommitted work\n" {
		t.Fatalf("work on disk was altered: %q", string(content))
	}
}

func TestRestartLostStartsFreshSessionAndAudits(t *testing.T) {
	ctx := context.Background()
	store, root := setupTestClient(t, "client-a")
	if err := os.MkdirAll(filepath.Join(root, "tickets", "t-19"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	dataDir := filepath.Join(t.TempDir(), "factory-data")
	auditStore, err := audit.Open(dataDir)
	if err != nil {
		t.Fatalf("audit.Open() error = %v", err)
	}
	defer func() { _ = auditStore.Close() }()

	rt1 := newFakeRuntime()
	mgr1, err := NewManager(store, rt1, Options{DataDir: dataDir, Audit: auditStore})
	if err != nil {
		t.Fatalf("NewManager(1) error = %v", err)
	}
	orig, err := mgr1.Start(ctx, StartRequest{
		ClientID: "client-a",
		Harness:  clients.HarnessAgy,
		TicketID: "T-19",
		WorkDir:  "tickets/t-19",
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	_ = mgr1.Close()

	rt2 := newFakeRuntime()
	mgr2, err := NewManager(store, rt2, Options{DataDir: dataDir, Audit: auditStore})
	if err != nil {
		t.Fatalf("NewManager(2) error = %v", err)
	}
	defer func() { _ = mgr2.Close() }()

	if _, err := mgr2.Recover(ctx); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}

	restarted, err := mgr2.RestartLost(ctx, orig.ID)
	if err != nil {
		t.Fatalf("RestartLost() error = %v", err)
	}
	if restarted.ID == orig.ID || restarted.ContainerID == orig.ContainerID {
		t.Fatalf("expected fresh session/container IDs, got same (%s, %s)", restarted.ID, restarted.ContainerID)
	}
	if restarted.State != StateRunning {
		t.Fatalf("restarted state = %q, want %q", restarted.State, StateRunning)
	}
	if restarted.ClientID != orig.ClientID || restarted.Harness != orig.Harness || restarted.TicketID != orig.TicketID ||
		restarted.HostWorkDir != orig.HostWorkDir || restarted.ContainerWorkDir != orig.ContainerWorkDir || restarted.Image != orig.Image {
		t.Fatalf("restarted session metadata mismatch: got %+v, want same context as %+v", restarted, orig)
	}

	if _, err := mgr2.RestartLost(ctx, "missing-id"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("RestartLost(missing) = %v, want ErrSessionNotFound", err)
	}
	if _, err := mgr2.RestartLost(ctx, restarted.ID); !errors.Is(err, ErrSessionNotLost) {
		t.Fatalf("RestartLost(running) = %v, want ErrSessionNotLost", err)
	}

	events, err := auditStore.Query(ctx, audit.Filter{Kind: audit.KindSessionRecover})
	if err != nil {
		t.Fatalf("audit.Query() error = %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 session.recover audit events, got %d", len(events))
	}
	if events[0].Details["action"] != "restart_lost" || events[0].Details["previous_session_id"] != orig.ID || events[0].Details["new_session_id"] != restarted.ID {
		t.Fatalf("unexpected restart_lost audit event: %+v", events[0])
	}
}

func TestRecoverMismatchedContainerIDRemovedAndMarkedLost(t *testing.T) {
	ctx := context.Background()
	store, _ := setupTestClient(t, "client-a")
	dataDir := filepath.Join(t.TempDir(), "factory-data")

	rt1 := newFakeRuntime()
	mgr1, err := NewManager(store, rt1, Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager(1) error = %v", err)
	}
	sess, err := mgr1.Start(ctx, StartRequest{ClientID: "client-a"})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	_ = mgr1.Close()

	rt2 := newFakeRuntime()
	rt2.listedContainers = []runtime.SessionContainerInfo{
		{
			ID:        "ctr-stale-mismatch",
			SessionID: sess.ID,
			ClientID:  "client-a",
			Running:   true,
			Status:    "running",
			Labels:    map[string]string{runtime.LabelManaged: "true", runtime.LabelKind: runtime.KindSession},
		},
	}
	mgr2, err := NewManager(store, rt2, Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager(2) error = %v", err)
	}
	defer func() { _ = mgr2.Close() }()

	report, err := mgr2.Recover(ctx)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if !slices.Equal(report.RemovedContainers, []string{"ctr-stale-mismatch"}) {
		t.Fatalf("RemovedContainers = %v, want [ctr-stale-mismatch]", report.RemovedContainers)
	}
	if !slices.Equal(report.LostSessions, []string{sess.ID}) {
		t.Fatalf("LostSessions = %v, want [%s]", report.LostSessions, sess.ID)
	}
	got, err := mgr2.Get(sess.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.State != StateLost {
		t.Fatalf("session state = %q, want %q", got.State, StateLost)
	}
}

func TestLostStateSurvivesReloadAndRestartWithFixedClock(t *testing.T) {
	ctx := context.Background()
	store, root := setupTestClient(t, "client-a")
	if err := os.MkdirAll(filepath.Join(root, "wt-fixed"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	dataDir := filepath.Join(t.TempDir(), "factory-data")
	fixedNow := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

	mgr1, err := NewManager(store, newFakeRuntime(), Options{
		DataDir: dataDir,
		Now:     func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewManager(1) error = %v", err)
	}
	orig, err := mgr1.Start(ctx, StartRequest{
		ClientID: "client-a",
		Harness:  clients.HarnessClaude,
		WorkDir:  "wt-fixed",
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	_ = mgr1.Close()

	mgr2, err := NewManager(store, newFakeRuntime(), Options{
		DataDir: dataDir,
		Now:     func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewManager(2) error = %v", err)
	}
	if _, err := mgr2.Recover(ctx); err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	_ = mgr2.Close()

	// Reload from SQLite a third time with the exact same fixed Now clock.
	mgr3, err := NewManager(store, newFakeRuntime(), Options{
		DataDir: dataDir,
		Now:     func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewManager(3) error = %v", err)
	}
	defer func() { _ = mgr3.Close() }()

	persistedLost, err := mgr3.Get(orig.ID)
	if err != nil {
		t.Fatalf("Get(orig) after reload error = %v", err)
	}
	if persistedLost.State != StateLost {
		t.Fatalf("persisted state = %q, want %q", persistedLost.State, StateLost)
	}

	restarted, err := mgr3.RestartLost(ctx, orig.ID)
	if err != nil {
		t.Fatalf("RestartLost() error = %v", err)
	}
	if restarted.ID == orig.ID {
		t.Fatalf("RestartLost() collided with lost session ID %q", orig.ID)
	}
	// Original lost row must still exist and remain StateLost.
	origAfter, err := mgr3.Get(orig.ID)
	if err != nil {
		t.Fatalf("Get(orig) after RestartLost error = %v", err)
	}
	if origAfter.State != StateLost {
		t.Fatalf("orig state after RestartLost = %q, want %q", origAfter.State, StateLost)
	}
}

func TestRecoverFailClosedWhenStopRunningContainerFails(t *testing.T) {
	ctx := context.Background()
	store, root := setupTestClient(t, "client-a")
	for _, sub := range []string{"wt-stuck", "wt-gone"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			t.Fatalf("MkdirAll(%s) error = %v", sub, err)
		}
	}
	dataDir := filepath.Join(t.TempDir(), "factory-data")

	mgr1, err := NewManager(store, newFakeRuntime(), Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager(1) error = %v", err)
	}
	sessStuck, err := mgr1.Start(ctx, StartRequest{ClientID: "client-a", WorkDir: "wt-stuck"})
	if err != nil {
		t.Fatalf("Start(stuck) error = %v", err)
	}
	sessGone, err := mgr1.Start(ctx, StartRequest{ClientID: "client-a", WorkDir: "wt-gone"})
	if err != nil {
		t.Fatalf("Start(gone) error = %v", err)
	}
	_ = mgr1.Close()

	rt2 := &orphanCleaningFakeRuntime{fakeRuntime: newFakeRuntime()}
	rt2.errStop = errors.New("stop failed")
	rt2.listedContainers = []runtime.SessionContainerInfo{
		{
			ID:        sessStuck.ContainerID,
			SessionID: sessStuck.ID,
			ClientID:  "client-a",
			Running:   true,
			Status:    "running",
			Labels:    map[string]string{runtime.LabelManaged: "true", runtime.LabelKind: runtime.KindSession},
		},
	}

	mgr2, err := NewManager(store, rt2, Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewManager(2) error = %v", err)
	}
	defer func() { _ = mgr2.Close() }()

	report, err := mgr2.Recover(ctx)
	if err == nil || !errors.Is(err, rt2.errStop) {
		t.Fatalf("Recover() err = %v, want error wrapping %v", err, rt2.errStop)
	}
	if !slices.Equal(report.LostSessions, []string{sessGone.ID}) {
		t.Fatalf("LostSessions = %v, want [%s]", report.LostSessions, sessGone.ID)
	}
	if got, gerr := mgr2.Get(sessStuck.ID); gerr != nil || got.State != StateRunning {
		t.Fatalf("stuck session = %+v (err=%v), want StateRunning", got, gerr)
	}
	if !rt2.gotActive[sessStuck.ID] {
		t.Fatalf("expected stuck session %s in active map passed to CleanupOrphanSessionResources, got %v", sessStuck.ID, rt2.gotActive)
	}
	if _, serr := mgr2.Start(ctx, StartRequest{ClientID: "client-a", WorkDir: "wt-stuck"}); !errors.Is(serr, ErrWriteLockHeld) {
		t.Fatalf("Start(wt-stuck) err = %v, want ErrWriteLockHeld", serr)
	}
	if _, rerr := mgr2.RestartLost(ctx, sessStuck.ID); !errors.Is(rerr, ErrSessionNotLost) {
		t.Fatalf("RestartLost(stuck) err = %v, want ErrSessionNotLost", rerr)
	}
}

func TestRecoverResyncsEgressWhenLastGitSessionLost(t *testing.T) {
	ctx := context.Background()
	store, _ := setupTestClient(t, "client-a")
	rec, err := store.Get("client-a")
	if err != nil {
		t.Fatal(err)
	}
	rec.Profile.Dependencies.HostPorts = []int{5432}
	if _, err := store.Update("client-a", rec.Profile); err != nil {
		t.Fatal(err)
	}

	rt := newFakeRuntime()
	broker := &fakeTCPBroker{port: 49152}
	mgr, err := NewManager(store, rt, Options{Broker: broker})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()

	sess, err := mgr.Start(ctx, StartRequest{ClientID: "client-a", WorkDir: "repo-a"})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if !slices.Equal(rt.configuredHostPorts, []int{5432, 49152}) {
		t.Fatalf("after Start, configuredHostPorts = %v, want [5432 49152]", rt.configuredHostPorts)
	}

	rt.listedContainers = nil
	report, err := mgr.Recover(ctx)
	if err != nil {
		t.Fatalf("Recover() error = %v", err)
	}
	if !slices.Equal(report.LostSessions, []string{sess.ID}) {
		t.Fatalf("LostSessions = %v, want [%s]", report.LostSessions, sess.ID)
	}
	if got, gerr := mgr.Get(sess.ID); gerr != nil || got.State != StateLost {
		t.Fatalf("session state = %v (err=%v), want StateLost", got.State, gerr)
	}
	if !slices.Equal(rt.configuredHostPorts, []int{5432}) {
		t.Fatalf("after Recover, configuredHostPorts = %v, want [5432]", rt.configuredHostPorts)
	}
}
