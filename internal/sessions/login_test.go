package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/clients"
)

type probingFakeRuntime struct {
	*fakeRuntime
	hasToken bool
	expired  bool
	probeErr error
	probed   []string
}

func (p *probingFakeRuntime) ProbeLoginStatus(_ context.Context, clientID string, harness string, loginVolume string) (bool, bool, error) {
	p.probed = append(p.probed, clientID+":"+harness+":"+loginVolume)
	if p.probeErr != nil {
		return false, false, p.probeErr
	}
	return p.hasToken, p.expired, nil
}

func createSecondClient(t *testing.T, store *clients.Store, baseDir, id string, loginVols map[clients.Harness]string) {
	t.Helper()
	root := filepath.Join(baseDir, "clients", id)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := store.Create(clients.Profile{
		ID:               id,
		Name:             "Client " + id,
		Root:             root,
		DefaultHarness:   clients.HarnessClaude,
		DefaultBaseImage: "acf-session:local",
		LoginVolumes:     loginVols,
		Limits: clients.ResourceLimits{
			MemoryMB:        2048,
			ServiceMemoryMB: clients.DefaultServiceMemoryMB,
			CPUs:            2,
			PIDs:            512,
		},
		Allowlist: clients.DefaultAllowlist(clients.HarnessClaude),
	})
	if err != nil {
		t.Fatalf("store.Create(%s): %v", id, err)
	}
}

func TestStartLoginSessionClaudeAndAgy(t *testing.T) {
	store, _ := setupTestClient(t, "acme")
	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ctx := context.Background()

	resClaude, err := mgr.StartLoginSession(ctx, "acme", clients.HarnessClaude, false)
	if err != nil {
		t.Fatalf("StartLoginSession(claude): %v", err)
	}
	if resClaude.SharedWarning != nil {
		t.Fatalf("expected no shared warning, got %+v", resClaude.SharedWarning)
	}
	if resClaude.Session.Harness != clients.HarnessClaude || !resClaude.Session.ReadOnly {
		t.Fatalf("unexpected claude login session: %+v", resClaude.Session)
	}

	resAgy, err := mgr.StartLoginSession(ctx, "acme", clients.HarnessAgy, false)
	if err != nil {
		t.Fatalf("StartLoginSession(agy): %v", err)
	}
	if resAgy.Session.Harness != clients.HarnessAgy || !resAgy.Session.ReadOnly {
		t.Fatalf("unexpected agy login session: %+v", resAgy.Session)
	}

	if len(rt.startedSpecs) != 2 {
		t.Fatalf("expected 2 started specs, got %d", len(rt.startedSpecs))
	}

	claudeSpec := rt.startedSpecs[0]
	if claudeSpec.LoginVolume != "acf-login-claude-acme" || claudeSpec.Harness != "claude" || !claudeSpec.ReadOnlyWork || !claudeSpec.Tty || !claudeSpec.OpenStdin {
		t.Fatalf("unexpected claude container spec: %+v", claudeSpec)
	}
	if !strings.Contains(strings.Join(claudeSpec.Cmd, " "), "claude auth login") {
		t.Fatalf("expected claude auth login command, got %v", claudeSpec.Cmd)
	}

	agySpec := rt.startedSpecs[1]
	if agySpec.LoginVolume != "acf-login-agy-acme" || agySpec.Harness != "agy" || !agySpec.ReadOnlyWork || !agySpec.Tty || !agySpec.OpenStdin {
		t.Fatalf("unexpected agy container spec: %+v", agySpec)
	}
	if !strings.Contains(strings.Join(agySpec.Cmd, " "), "agy login --no-browser") {
		t.Fatalf("expected agy login --no-browser command, got %v", agySpec.Cmd)
	}
	if val, ok := agySpec.Env["DBUS_SESSION_BUS_ADDRESS"]; !ok || val != "" {
		t.Fatalf("expected empty DBUS_SESSION_BUS_ADDRESS for agy, got ok=%t val=%q", ok, val)
	}
}

func TestStartLoginSessionSharedVolumeRefusalAndConfirm(t *testing.T) {
	store, rootA := setupTestClient(t, "alpha")
	baseDir := filepath.Dir(filepath.Dir(rootA))
	createSecondClient(t, store, baseDir, "zeta", map[clients.Harness]string{
		clients.HarnessClaude: "acf-login-claude-alpha", // intentionally shared with alpha
		clients.HarnessAgy:    "acf-login-agy-zeta",
	})

	rt := newFakeRuntime()
	var warnings []SharedAccountWarning
	mgr, err := NewManager(store, rt, Options{
		OnSharedAccountWarning: func(_ context.Context, w SharedAccountWarning) {
			warnings = append(warnings, w)
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	// Add a third client out of alphabetical order to verify OtherClientIDs is sorted.
	createSecondClient(t, store, baseDir, "beta", map[clients.Harness]string{
		clients.HarnessClaude: "acf-login-claude-alpha",
		clients.HarnessAgy:    "acf-login-agy-beta",
	})

	ctx := context.Background()

	// Unconfirmed shared login volume must be refused before starting a container.
	res, err := mgr.StartLoginSession(ctx, "alpha", clients.HarnessClaude, false)
	if !errors.Is(err, ErrSharedLoginVolume) {
		t.Fatalf("expected ErrSharedLoginVolume, got %v", err)
	}
	if res.SharedWarning == nil {
		t.Fatal("expected SharedWarning on refusal")
	}
	if res.SharedWarning.ClientID != "alpha" ||
		!slices.Equal(res.SharedWarning.OtherClientIDs, []string{"beta", "zeta"}) ||
		res.SharedWarning.Harness != clients.HarnessClaude ||
		res.SharedWarning.LoginVolume != "acf-login-claude-alpha" {
		t.Fatalf("unexpected SharedWarning: %+v", res.SharedWarning)
	}
	if len(rt.startedSpecs) != 0 {
		t.Fatalf("expected 0 containers started on refusal, got %d", len(rt.startedSpecs))
	}
	if len(warnings) != 0 {
		t.Fatalf("expected 0 warning hook calls on refusal, got %d", len(warnings))
	}

	// Failed container start must NOT invoke the warning hook even when confirmed.
	rt.errStart = errors.New("container start failed")
	if _, err := mgr.StartLoginSession(ctx, "alpha", clients.HarnessClaude, true); err == nil {
		t.Fatal("expected error on failed container start")
	}
	if len(warnings) != 0 {
		t.Fatalf("expected 0 warning hook calls on failed start, got %d", len(warnings))
	}
	rt.errStart = nil

	// Confirmed shared login volume proceeds, returns the warning, and invokes the hook once.
	resOK, err := mgr.StartLoginSession(ctx, "alpha", clients.HarnessClaude, true)
	if err != nil {
		t.Fatalf("StartLoginSession(confirmed): %v", err)
	}
	if resOK.SharedWarning == nil || !slices.Equal(resOK.SharedWarning.OtherClientIDs, []string{"beta", "zeta"}) {
		t.Fatalf("expected SharedWarning on confirmed start, got %+v", resOK.SharedWarning)
	}
	if len(rt.startedSpecs) != 1 {
		t.Fatalf("expected 1 container started after confirm, got %d", len(rt.startedSpecs))
	}
	if len(warnings) != 1 {
		t.Fatalf("expected 1 warning hook call on confirmed start, got %d", len(warnings))
	}
	if warnings[0].ClientID != "alpha" ||
		!slices.Equal(warnings[0].OtherClientIDs, []string{"beta", "zeta"}) ||
		warnings[0].Harness != clients.HarnessClaude ||
		warnings[0].LoginVolume != "acf-login-claude-alpha" {
		t.Fatalf("unexpected warning hook payload: %+v", warnings[0])
	}
}

func TestCheckLoginStatusAndHostIsolation(t *testing.T) {
	fakeHome := canonicalTempDir(t)
	t.Setenv("HOME", fakeHome)
	hostClaudeDir := filepath.Join(fakeHome, ".claude")
	hostGeminiDir := filepath.Join(fakeHome, ".gemini")
	if err := os.MkdirAll(hostClaudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hostGeminiDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostClaudeDir, "credentials.json"), []byte(`{"token":"host-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostGeminiDir, "creds.json"), []byte(`{"token":"host-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	store, _ := setupTestClient(t, "acme")
	ctx := context.Background()

	// Without a prober, status must fail closed to "log in again" for both harnesses without reading host ~/.claude or ~/.gemini.
	plainRT := newFakeRuntime()
	plainMgr, err := NewManager(store, plainRT, Options{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	for _, h := range []clients.Harness{clients.HarnessClaude, clients.HarnessAgy} {
		st, err := plainMgr.CheckLoginStatus(ctx, "acme", h)
		if err != nil {
			t.Fatalf("CheckLoginStatus(no-prober, %s): %v", h, err)
		}
		if st.HasToken || st.State != LoginStateLogInAgain {
			t.Fatalf("expected log in again without prober for %s, got %+v", h, st)
		}
	}

	// StartLoginSession must never mount or pass host ~/.claude or ~/.gemini in SessionContainerSpec.
	for _, h := range []clients.Harness{clients.HarnessClaude, clients.HarnessAgy} {
		if _, err := plainMgr.StartLoginSession(ctx, "acme", h, false); err != nil {
			t.Fatalf("StartLoginSession(%s): %v", h, err)
		}
	}
	for _, spec := range plainRT.startedSpecs {
		for _, field := range []string{spec.ClientRoot, spec.WorkDir, spec.LoginVolume, spec.CacheVolume} {
			if strings.Contains(field, fakeHome) || strings.Contains(field, ".claude") || strings.Contains(field, ".gemini") {
				t.Fatalf("host config path leaked into SessionContainerSpec field %q: %+v", field, spec)
			}
		}
		for k, v := range spec.Env {
			if strings.Contains(k, fakeHome) || strings.Contains(v, fakeHome) {
				t.Fatalf("host HOME leaked into SessionContainerSpec.Env[%q]=%q", k, v)
			}
		}
	}

	// With a prober, test missing, expired, active, and probeErr states.
	prober := &probingFakeRuntime{fakeRuntime: newFakeRuntime()}
	mgr, err := NewManager(store, prober, Options{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	// Missing token -> "log in again".
	prober.hasToken, prober.expired = false, false
	has, err := mgr.HasLoginToken(ctx, "acme", clients.HarnessClaude)
	if err != nil || has {
		t.Fatalf("expected has=false err=nil, got has=%t err=%v", has, err)
	}

	// Expired token -> "log in again".
	prober.hasToken, prober.expired = true, true
	st, err := mgr.CheckLoginStatus(ctx, "acme", clients.HarnessAgy)
	if err != nil {
		t.Fatalf("CheckLoginStatus(expired): %v", err)
	}
	if st.HasToken || st.State != LoginStateLogInAgain {
		t.Fatalf("expected log in again for expired token, got %+v", st)
	}

	// Active token -> authenticated.
	prober.hasToken, prober.expired = true, false
	st, err = mgr.CheckLoginStatus(ctx, "acme", clients.HarnessClaude)
	if err != nil {
		t.Fatalf("CheckLoginStatus(active): %v", err)
	}
	if !st.HasToken || st.State != LoginStateAuthenticated {
		t.Fatalf("expected authenticated, got %+v", st)
	}

	// Probe error -> fail closed to "log in again" / false and return the error.
	probeBoom := errors.New("probe failed")
	prober.probeErr = probeBoom
	st, err = mgr.CheckLoginStatus(ctx, "acme", clients.HarnessAgy)
	if !errors.Is(err, probeBoom) {
		t.Fatalf("expected probeErr, got %v", err)
	}
	if st.HasToken || st.State != LoginStateLogInAgain {
		t.Fatalf("expected fail-closed log in again on probeErr, got %+v", st)
	}
	has, err = mgr.HasLoginToken(ctx, "acme", clients.HarnessClaude)
	if !errors.Is(err, probeBoom) || has {
		t.Fatalf("expected has=false and probeErr, got has=%t err=%v", has, err)
	}

	wantProbed := []string{
		"acme:claude:acf-login-claude-acme",
		"acme:agy:acf-login-agy-acme",
		"acme:claude:acf-login-claude-acme",
		"acme:agy:acf-login-agy-acme",
		"acme:claude:acf-login-claude-acme",
	}
	if !slices.Equal(prober.probed, wantProbed) {
		t.Fatalf("unexpected probed calls: got %v, want %v", prober.probed, wantProbed)
	}
}

func TestStartLoginSessionValidationAndDefaultHarness(t *testing.T) {
	store, root := setupTestClient(t, "acme")
	baseDir := filepath.Dir(filepath.Dir(root))

	// Write profile JSON directly to bypass Store.Create applyDefaults, which would populate agy.
	noAgyRoot := filepath.Join(baseDir, "clients", "no-agy-vol")
	if err := os.MkdirAll(noAgyRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	noAgyBytes, err := json.Marshal(clients.Profile{
		ID:               "no-agy-vol",
		Name:             "Client no-agy-vol",
		Root:             noAgyRoot,
		DefaultHarness:   clients.HarnessClaude,
		DefaultBaseImage: "acf-session:local",
		LoginVolumes: map[clients.Harness]string{
			clients.HarnessClaude: "acf-login-claude-only",
		},
		Limits: clients.ResourceLimits{
			MemoryMB: 2048,
			CPUs:     2,
			PIDs:     512,
		},
		Allowlist: clients.DefaultAllowlist(clients.HarnessClaude),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, "data", "clients", "no-agy-vol.json"), noAgyBytes, 0o600); err != nil {
		t.Fatalf("write no-agy-vol.json: %v", err)
	}

	rt := newFakeRuntime()
	mgr, err := NewManager(store, rt, Options{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	ctx := context.Background()

	// Empty harness falls back to profile's DefaultHarness (claude).
	resDefault, err := mgr.StartLoginSession(ctx, "acme", "", false)
	if err != nil {
		t.Fatalf("StartLoginSession(default harness): %v", err)
	}
	if resDefault.Session.Harness != clients.HarnessClaude {
		t.Fatalf("expected fallback to DefaultHarness claude, got %q", resDefault.Session.Harness)
	}

	// Missing login volume for requested harness fails validation.
	if _, err := mgr.StartLoginSession(ctx, "no-agy-vol", clients.HarnessAgy, false); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for missing login volume, got %v", err)
	}
	if _, err := mgr.CheckLoginStatus(ctx, "no-agy-vol", clients.HarnessAgy); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for missing login volume in CheckLoginStatus, got %v", err)
	}

	if _, err := mgr.StartLoginSession(ctx, " ", clients.HarnessClaude, false); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for empty clientID, got %v", err)
	}
	if _, err := mgr.StartLoginSession(ctx, "missing", clients.HarnessClaude, false); !errors.Is(err, clients.ErrClientNotFound) {
		t.Fatalf("expected ErrClientNotFound, got %v", err)
	}
	if _, err := mgr.StartLoginSession(ctx, "acme", clients.Harness("codex"), false); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for unsupported harness, got %v", err)
	}

	// Removing client root marks the profile broken.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.StartLoginSession(ctx, "acme", clients.HarnessClaude, false); !errors.Is(err, ErrClientBroken) {
		t.Fatalf("expected ErrClientBroken, got %v", err)
	}
}
