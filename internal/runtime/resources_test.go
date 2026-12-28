package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

type fakeDocker struct {
	mu            sync.Mutex
	vols          map[string]volumeObj
	nets          map[string]networkObj
	volCreates    int
	netCreates    int
	lastNetReq    string
	lastVolFilter string
	emptyVolDel   bool
	reqCount      int
	podmanCreate  bool
	failStatus    int
	nextNetID     int
}

func (f *fakeDocker) assertVolFilter(t *testing.T, clientID string) {
	t.Helper()
	f.mu.Lock()
	raw := f.lastVolFilter
	f.mu.Unlock()
	var filters map[string][]string
	if err := json.Unmarshal([]byte(raw), &filters); err != nil {
		t.Fatalf("GET /volumes filters=%q invalid JSON: %v", raw, err)
	}
	want := []string{LabelManaged + "=true", LabelClient + "=" + clientID}
	for _, w := range want {
		if !slices.Contains(filters["label"], w) {
			t.Fatalf("GET /volumes filters.label=%v missing %q", filters["label"], w)
		}
	}
}

func startFakeDocker(t *testing.T) (*fakeDocker, *EngineClient) {
	t.Helper()
	fd := &fakeDocker{vols: map[string]volumeObj{}, nets: map[string]networkObj{}}
	sock := filepath.Join(tempRoot(t), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen %s: %v", sock, err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(fd.serveHTTP)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := NewEngineClient(EngineInfo{Kind: EngineDockerEngine, SocketPath: sock})
	if err != nil {
		t.Fatalf("NewEngineClient: %v", err)
	}
	return fd, c
}

func (f *fakeDocker) serveHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqCount++
	if f.failStatus != 0 {
		w.WriteHeader(f.failStatus)
		_, _ = fmt.Fprintf(w, `{"message":"injected failure %d"}`, f.failStatus)
		return
	}
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/volumes":
		f.lastVolFilter = r.URL.Query().Get("filters")
		var out []volumeObj
		for _, v := range f.vols {
			out = append(out, v)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": out})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/volumes/"):
		if v, ok := f.vols[strings.TrimPrefix(p, "/volumes/")]; ok {
			_ = json.NewEncoder(w).Encode(v)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodPost && p == "/volumes/create":
		var v volumeObj
		_ = json.NewDecoder(r.Body).Decode(&v)
		f.volCreates++
		f.vols[v.Name] = v
		if f.podmanCreate {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(v)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/volumes/"):
		name := strings.TrimPrefix(p, "/volumes/")
		if name == "" {
			f.emptyVolDel = true
		}
		if _, ok := f.vols[name]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(f.vols, name)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/networks/"):
		if n, ok := f.nets[strings.TrimPrefix(p, "/networks/")]; ok {
			_ = json.NewEncoder(w).Encode(n)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodPost && p == "/networks/create":
		raw, _ := io.ReadAll(r.Body)
		f.lastNetReq = string(raw)
		var n networkObj
		_ = json.Unmarshal(raw, &n)
		f.netCreates++
		f.nextNetID++
		n.ID = fmt.Sprintf("net-%d", f.nextNetID)
		f.nets[n.Name] = n
		if f.podmanCreate {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": n.ID})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/networks/"):
		key := strings.TrimPrefix(p, "/networks/")
		for name, n := range f.nets {
			if name == key || n.ID == key {
				delete(f.nets, name)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestEnsureResourcesIdempotentSharedAndPodman(t *testing.T) {
	ctx := context.Background()
	fd, c := startFakeDocker(t)
	specA := ClientResourceSpec{ClientID: "northwind", Overlays: []string{"venv", "node-modules", "venv"}}
	res1, err := c.EnsureClientResources(ctx, specA)
	if err != nil {
		t.Fatalf("first EnsureClientResources: %v", err)
	}
	if res1.CacheVolume != "acf-cache-northwind" || res1.NetworkName != "acf-net-northwind" || res1.NetworkID == "" ||
		res1.LoginVolumes["claude"] != "login-northwind-claude" || res1.LoginVolumes["agy"] != "login-northwind-agy" ||
		res1.Overlays["node-modules"] != "acf-overlay-northwind-node-modules" || res1.Overlays["venv"] != "acf-overlay-northwind-venv" {
		t.Fatalf("unexpected resources: %+v", res1)
	}
	if !strings.Contains(fd.lastNetReq, `"Driver":"bridge"`) || !strings.Contains(fd.lastNetReq, `"CheckDuplicate":true`) || !strings.Contains(fd.lastNetReq, `"Internal":true`) || !strings.Contains(fd.lastNetReq, `"EnableIPv6":false`) {
		t.Fatalf("network create payload missing isolation fields: %s", fd.lastNetReq)
	}
	if fd.vols["login-northwind-claude"].Labels[LabelHarness] != "claude" || fd.vols["acf-overlay-northwind-venv"].Labels[LabelOverlay] != "venv" ||
		fd.nets["acf-net-northwind"].Labels[LabelKind] != KindClientInternal || fd.nets["acf-net-northwind"].Labels[LabelClient] != "northwind" {
		t.Fatalf("missing expected factory labels: vols=%+v nets=%+v", fd.vols, fd.nets)
	}
	vc, nc := fd.volCreates, fd.netCreates
	res2, err := c.EnsureClientResources(ctx, specA)
	if err != nil || fd.volCreates != vc || fd.netCreates != nc || res2.NetworkID != res1.NetworkID || !maps.Equal(res2.LoginVolumes, res1.LoginVolumes) || !maps.Equal(res2.Overlays, res1.Overlays) {
		t.Fatalf("idempotency violated: err=%v creates=(%d->%d,%d->%d) res2=%+v", err, vc, fd.volCreates, nc, fd.netCreates, res2)
	}
	// Podman 200 OK on create + shared managed login volume from client A.
	fd.podmanCreate = true
	resB, err := c.EnsureClientResources(ctx, ClientResourceSpec{
		ClientID: "harbor", LoginVolumes: map[string]string{"claude": "login-northwind-claude"}, Overlays: []string{"node-modules"},
	})
	if err != nil {
		t.Fatalf("shared login + podman 200 failed: %v", err)
	}
	if resB.LoginVolumes["claude"] != "login-northwind-claude" || resB.LoginVolumes["agy"] != "login-harbor-agy" ||
		resB.CacheVolume != "acf-cache-harbor" || resB.NetworkName != "acf-net-harbor" || resB.NetworkID == res1.NetworkID {
		t.Fatalf("unexpected client B resources: %+v", resB)
	}
}

func TestEnsureResourcesFailClosedValidationAndDrift(t *testing.T) {
	ctx := context.Background()
	for _, badSock := range []string{"", "rel.sock", "ftp://127.0.0.1:2375", "tcp://127.0.0.1", "tcp://"} {
		if _, err := NewEngineClient(EngineInfo{SocketPath: badSock}); !errors.Is(err, ErrEngineUnavailable) {
			t.Errorf("NewEngineClient(%q) err = %v; want ErrEngineUnavailable", badSock, err)
		}
	}
	if _, err := (&EngineClient{}).EnsureClientResources(ctx, ClientResourceSpec{ClientID: "a"}); !errors.Is(err, ErrEngineUnavailable) {
		t.Fatalf("zero client err = %v; want ErrEngineUnavailable", err)
	}
	fd, c := startFakeDocker(t)
	badSpecs := []ClientResourceSpec{
		{ClientID: ""}, {ClientID: "UPPER"}, {ClientID: "../x"},
		{ClientID: "ok", LoginVolumes: map[string]string{"codex": "login-ok-codex"}},
		{ClientID: "ok", LoginVolumes: map[string]string{"claude": "../bad"}},
		{ClientID: "ok", LoginVolumes: map[string]string{"claude": ""}},
		{ClientID: "ok", LoginVolumes: map[string]string{"claude": "acf-cache-ok"}},
		{ClientID: "ok", LoginVolumes: map[string]string{"claude": "same-vol", "agy": "same-vol"}},
		{ClientID: "ok", Overlays: []string{"BAD_KEY"}}, {ClientID: "ok", Overlays: []string{""}},
	}
	for _, s := range badSpecs {
		if _, err := c.EnsureClientResources(ctx, s); !errors.Is(err, ErrInvalidResourceSpec) {
			t.Errorf("spec %+v err = %v; want ErrInvalidResourceSpec", s, err)
		}
	}
	if fd.reqCount != 0 {
		t.Fatalf("invalid specs issued %d API calls; want 0", fd.reqCount)
	}

	driftCases := []struct {
		name  string
		spec  ClientResourceSpec
		setup func(*fakeDocker)
	}{
		{"net-not-internal", ClientResourceSpec{}, func(f *fakeDocker) {
			f.nets["acf-net-d"] = networkObj{ID: "n1", Name: "acf-net-d", Driver: "bridge", Internal: false, Labels: map[string]string{LabelManaged: "true", LabelClient: "d", LabelKind: KindClientInternal}}
		}},
		{"net-ipv6-enabled", ClientResourceSpec{}, func(f *fakeDocker) {
			f.nets["acf-net-d"] = networkObj{ID: "n1", Name: "acf-net-d", Driver: "bridge", Internal: true, EnableIPv6: true, Labels: map[string]string{LabelManaged: "true", LabelClient: "d", LabelKind: KindClientInternal}}
		}},
		{"net-wrong-driver", ClientResourceSpec{}, func(f *fakeDocker) {
			f.nets["acf-net-d"] = networkObj{ID: "n1", Name: "acf-net-d", Driver: "macvlan", Internal: true, Labels: map[string]string{LabelManaged: "true", LabelClient: "d", LabelKind: KindClientInternal}}
		}},
		{"net-unmanaged-null-labels", ClientResourceSpec{}, func(f *fakeDocker) {
			f.nets["acf-net-d"] = networkObj{ID: "n1", Name: "acf-net-d", Driver: "bridge", Internal: true, Labels: nil}
		}},
		{"net-other-client", ClientResourceSpec{}, func(f *fakeDocker) {
			f.nets["acf-net-d"] = networkObj{ID: "n1", Name: "acf-net-d", Driver: "bridge", Internal: true, Labels: map[string]string{LabelManaged: "true", LabelClient: "other", LabelKind: KindClientInternal}}
		}},
		{"vol-unmanaged-null-labels", ClientResourceSpec{}, func(f *fakeDocker) { f.vols["acf-cache-d"] = volumeObj{Name: "acf-cache-d", Labels: nil} }},
		{"cache-other-client", ClientResourceSpec{}, func(f *fakeDocker) {
			f.vols["acf-cache-d"] = volumeObj{Name: "acf-cache-d", Labels: map[string]string{LabelManaged: "true", LabelClient: "other", LabelKind: KindCache}}
		}},
		{"overlay-other-client", ClientResourceSpec{}, func(f *fakeDocker) {
			f.vols["acf-overlay-d-nm"] = volumeObj{Name: "acf-overlay-d-nm", Labels: map[string]string{LabelManaged: "true", LabelClient: "other", LabelKind: KindOverlay, LabelOverlay: "nm"}}
		}},
		{"overlay-missing-label", ClientResourceSpec{}, func(f *fakeDocker) {
			f.vols["acf-overlay-d-nm"] = volumeObj{Name: "acf-overlay-d-nm", Labels: map[string]string{LabelManaged: "true", LabelClient: "d", LabelKind: KindOverlay}}
		}},
		{"overlay-wrong-label", ClientResourceSpec{}, func(f *fakeDocker) {
			f.vols["acf-overlay-d-nm"] = volumeObj{Name: "acf-overlay-d-nm", Labels: map[string]string{LabelManaged: "true", LabelClient: "d", LabelKind: KindOverlay, LabelOverlay: "venv"}}
		}},
		{"login-wrong-kind", ClientResourceSpec{}, func(f *fakeDocker) {
			f.vols["login-d-claude"] = volumeObj{Name: "login-d-claude", Labels: map[string]string{LabelManaged: "true", LabelClient: "d", LabelKind: KindCache}}
		}},
		{"login-unmanaged", ClientResourceSpec{}, func(f *fakeDocker) { f.vols["login-d-claude"] = volumeObj{Name: "login-d-claude"} }},
		{"login-missing-harness", ClientResourceSpec{}, func(f *fakeDocker) {
			f.vols["login-d-claude"] = volumeObj{Name: "login-d-claude", Labels: map[string]string{LabelManaged: "true", LabelClient: "d", LabelKind: KindLogin}}
		}},
		{"login-cross-harness-reuse", ClientResourceSpec{ClientID: "d", LoginVolumes: map[string]string{"agy": "login-a-claude"}}, func(f *fakeDocker) {
			f.vols["login-a-claude"] = volumeObj{Name: "login-a-claude", Labels: map[string]string{LabelManaged: "true", LabelClient: "a", LabelKind: KindLogin, LabelHarness: "claude"}}
		}},
	}
	for _, tc := range driftCases {
		t.Run(tc.name, func(t *testing.T) {
			f, cli := startFakeDocker(t)
			tc.setup(f)
			spec := tc.spec
			if spec.ClientID == "" {
				spec = ClientResourceSpec{ClientID: "d", Overlays: []string{"nm"}}
			}
			if _, err := cli.EnsureClientResources(ctx, spec); !errors.Is(err, ErrResourceDrift) {
				t.Fatalf("got err=%v; want ErrResourceDrift", err)
			}
		})
	}

	fd.failStatus = http.StatusInternalServerError
	if _, err := c.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "err500"}); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("HTTP 500 err = %v", err)
	}
	dead, _ := NewEngineClient(EngineInfo{SocketPath: filepath.Join(tempRoot(t), "missing.sock")})
	if _, err := dead.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "dead"}); !errors.Is(err, ErrEngineUnavailable) {
		t.Fatalf("unreachable socket err = %v; want ErrEngineUnavailable", err)
	}
}

func TestRemoveClientResourcesIsolationAndSafety(t *testing.T) {
	ctx := context.Background()
	fd, c := startFakeDocker(t)
	if _, err := c.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "alpha", Overlays: []string{"node-modules"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EnsureClientResources(ctx, ClientResourceSpec{
		ClientID: "beta", LoginVolumes: map[string]string{"claude": "login-alpha-claude"}, Overlays: []string{"venv"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EnsureClientResources(ctx, ClientResourceSpec{
		ClientID: "gamma", LoginVolumes: map[string]string{"claude": "custom-gamma-claude"},
	}); err != nil {
		t.Fatal(err)
	}
	fd.vols[""] = volumeObj{Name: "", Labels: map[string]string{LabelManaged: "true", LabelClient: "beta", LabelKind: KindOverlay}}
	fd.vols["user-unmanaged"] = volumeObj{Name: "user-unmanaged"}
	fd.nets["user-net"] = networkObj{ID: "u1", Name: "user-net"}

	// IncludeLoginVolumes=false removes beta's network, cache, overlay, keeps login volumes, alpha, and unmanaged.
	if err := c.RemoveClientResources(ctx, "beta", RemoveOptions{IncludeLoginVolumes: false}); err != nil {
		t.Fatalf("remove beta (keep logins): %v", err)
	}
	fd.assertVolFilter(t, "beta")
	if fd.emptyVolDel {
		t.Fatal("RemoveClientResources attempted to delete empty volume name")
	}
	if _, ok := fd.nets["acf-net-beta"]; ok {
		t.Fatal("acf-net-beta still exists")
	}
	if _, ok := fd.vols["acf-cache-beta"]; ok {
		t.Fatal("acf-cache-beta still exists")
	}
	if _, ok := fd.vols["acf-overlay-beta-venv"]; ok {
		t.Fatal("acf-overlay-beta-venv still exists")
	}
	if _, ok := fd.vols["login-beta-agy"]; !ok {
		t.Fatal("login-beta-agy should be preserved when IncludeLoginVolumes=false")
	}

	// IncludeLoginVolumes=true removes beta-owned login volume, never touches shared alpha login or alpha/unmanaged resources, and ignores 404s.
	if err := c.RemoveClientResources(ctx, "beta", RemoveOptions{IncludeLoginVolumes: true}); err != nil {
		t.Fatalf("remove beta (with logins): %v", err)
	}
	if _, ok := fd.vols["login-beta-agy"]; ok {
		t.Fatal("login-beta-agy should have been removed")
	}
	for _, keep := range []string{"login-alpha-claude", "login-alpha-agy", "acf-cache-alpha", "acf-overlay-alpha-node-modules", "user-unmanaged"} {
		if _, ok := fd.vols[keep]; !ok {
			t.Fatalf("expected volume %q to remain", keep)
		}
	}
	if _, ok := fd.nets["acf-net-alpha"]; !ok {
		t.Fatal("alpha network should remain")
	}
	// Idempotent remove on absent resources (404s ignored).
	if err := c.RemoveClientResources(ctx, "beta", RemoveOptions{IncludeLoginVolumes: true}); err != nil {
		t.Fatalf("second remove beta should ignore 404: %v", err)
	}

	// Custom-named client-owned login volume discovered via GET /volumes?filters=...: kept when false, removed when true.
	if err := c.RemoveClientResources(ctx, "gamma", RemoveOptions{IncludeLoginVolumes: false}); err != nil {
		t.Fatalf("remove gamma (keep logins): %v", err)
	}
	fd.assertVolFilter(t, "gamma")
	if _, ok := fd.vols["custom-gamma-claude"]; !ok {
		t.Fatal("custom-gamma-claude should be preserved when IncludeLoginVolumes=false")
	}
	if err := c.RemoveClientResources(ctx, "gamma", RemoveOptions{IncludeLoginVolumes: true}); err != nil {
		t.Fatalf("remove gamma (with logins): %v", err)
	}
	fd.assertVolFilter(t, "gamma")
	if _, ok := fd.vols["custom-gamma-claude"]; ok {
		t.Fatal("custom-gamma-claude should have been removed when IncludeLoginVolumes=true")
	}
	if _, ok := fd.vols["login-gamma-agy"]; ok {
		t.Fatal("login-gamma-agy should have been removed when IncludeLoginVolumes=true")
	}

	// Refuse unmanaged or foreign-owned collisions on deterministic names without deleting them.
	fd.nets["acf-net-unm"] = networkObj{ID: "x1", Name: "acf-net-unm"}
	if err := c.RemoveClientResources(ctx, "unm", RemoveOptions{IncludeLoginVolumes: true}); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("unmanaged net remove err = %v; want ErrResourceDrift", err)
	}
	if _, ok := fd.nets["acf-net-unm"]; !ok {
		t.Fatal("unmanaged network was deleted")
	}
	fd.vols["acf-cache-forn"] = volumeObj{Name: "acf-cache-forn", Labels: map[string]string{LabelManaged: "true", LabelClient: "alpha", LabelKind: KindCache}}
	if err := c.RemoveClientResources(ctx, "forn", RemoveOptions{}); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("foreign cache remove err = %v; want ErrResourceDrift", err)
	}
	if _, ok := fd.vols["acf-cache-forn"]; !ok {
		t.Fatal("foreign cache volume was deleted")
	}
	fd.vols["login-unmlog-claude"] = volumeObj{Name: "login-unmlog-claude"}
	if err := c.RemoveClientResources(ctx, "unmlog", RemoveOptions{IncludeLoginVolumes: true}); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("unmanaged login remove err = %v; want ErrResourceDrift", err)
	}
	if _, ok := fd.vols["login-unmlog-claude"]; !ok {
		t.Fatal("unmanaged login volume was deleted")
	}
	fd.vols["login-fornlog-agy"] = volumeObj{Name: "login-fornlog-agy", Labels: map[string]string{LabelManaged: "true", LabelClient: "alpha", LabelKind: KindLogin, LabelHarness: "agy"}}
	if err := c.RemoveClientResources(ctx, "fornlog", RemoveOptions{IncludeLoginVolumes: true}); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("foreign login remove err = %v; want ErrResourceDrift", err)
	}
	if _, ok := fd.vols["login-fornlog-agy"]; !ok {
		t.Fatal("foreign login volume was deleted")
	}
	if err := c.RemoveClientResources(ctx, "../bad", RemoveOptions{}); !errors.Is(err, ErrInvalidResourceSpec) {
		t.Fatalf("invalid id remove err = %v; want ErrInvalidResourceSpec", err)
	}
}

func TestNewEngineClientTCP(t *testing.T) {
	fd := &fakeDocker{vols: map[string]volumeObj{}, nets: map[string]networkObj{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(fd.serveHTTP)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	c, err := NewEngineClient(EngineInfo{Kind: EngineDockerEngine, SocketPath: "tcp://" + ln.Addr().String()})
	if err != nil {
		t.Fatalf("NewEngineClient tcp: %v", err)
	}
	res, err := c.EnsureClientResources(context.Background(), ClientResourceSpec{ClientID: "tcpclient"})
	if err != nil {
		t.Fatalf("EnsureClientResources over tcp: %v", err)
	}
	if res.NetworkName != "acf-net-tcpclient" || res.CacheVolume != "acf-cache-tcpclient" {
		t.Fatalf("unexpected tcp resources: %+v", res)
	}
}
