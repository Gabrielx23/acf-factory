package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func setupClientNet(t *testing.T, fd *fakeRuntimeDocker, clientID string) {
	t.Helper()
	fd.mu.Lock()
	defer fd.mu.Unlock()
	name := "acf-net-" + clientID
	fd.nets[name] = networkObj{
		ID: "net-" + clientID, Name: name, Driver: "bridge", Internal: true,
		Labels: map[string]string{LabelManaged: "true", LabelKind: KindClientInternal, LabelClient: clientID},
	}
}

func TestStartServiceContainerPostgresAndMySQLDefaults(t *testing.T) {
	fd, cli := startFakeRuntimeDocker(t)
	var pgCmd []string
	fd.execHandler = func(_ string, cmd []string) (string, string, int) {
		if len(cmd) > 0 && cmd[0] == "pg_isready" {
			pgCmd = slices.Clone(cmd)
			return "ok", "", 0
		}
		if len(cmd) > 0 && cmd[0] == "mysqladmin" {
			return "ok", "", 0
		}
		return "", "unexpected cmd", 1
	}

	ctx := context.Background()
	pgInfo, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{
		SessionID: "sess-1", ClientID: "client-a", Name: "postgres", Kind: ServicePostgres,
		Env: map[string]string{"POSTGRES_PASSWORD": "secret"},
	})
	if err != nil {
		t.Fatalf("StartServiceContainer(postgres): %v", err)
	}
	if !slices.Equal(pgCmd, []string{"pg_isready", "-h", "127.0.0.1", "-U", "postgres"}) {
		t.Fatalf("unexpected postgres healthcheck cmd: %v", pgCmd)
	}
	wantNet := "acf-svc-net-client-a-sess-1"
	if pgInfo.ServiceName != "postgres" || pgInfo.Kind != ServicePostgres || !pgInfo.Running || pgInfo.NetworkName != wantNet || pgInfo.VolumeName != "" {
		t.Fatalf("unexpected pgInfo: %+v", pgInfo)
	}

	myInfo, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{
		SessionID: "sess-1", ClientID: "client-a", Name: "mysql", Kind: ServiceMySQL,
		Env: map[string]string{"MYSQL_ROOT_PASSWORD": "secret"},
	})
	if err != nil {
		t.Fatalf("StartServiceContainer(mysql): %v", err)
	}
	if myInfo.ServiceName != "mysql" || myInfo.Kind != ServiceMySQL || !myInfo.Running || myInfo.NetworkName != wantNet {
		t.Fatalf("unexpected myInfo: %+v", myInfo)
	}

	fd.mu.Lock()
	defer fd.mu.Unlock()
	netObj, ok := fd.nets[wantNet]
	if !ok || !netObj.Internal || netObj.EnableIPv6 || netObj.Driver != "bridge" ||
		netObj.Labels[LabelManaged] != "true" || netObj.Labels[LabelKind] != KindSessionPrivate ||
		netObj.Labels[LabelClient] != "client-a" || netObj.Labels[LabelSession] != "sess-1" {
		t.Fatalf("unexpected session private network: ok=%t net=%+v", ok, netObj)
	}
	if len(fd.createdPayloads) != 2 {
		t.Fatalf("expected 2 created payloads, got %d", len(fd.createdPayloads))
	}
	for i, raw := range fd.createdPayloads {
		var payload struct {
			Labels     map[string]string
			HostConfig struct {
				Privileged  bool
				CapDrop     []string
				SecurityOpt []string
				Memory      int64
				MemorySwap  int64
				NetworkMode string
				Mounts      []mountSpec
			}
			NetworkingConfig struct {
				EndpointsConfig map[string]struct{ Aliases []string }
			}
		}
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatalf("unmarshal payload %d: %v", i, err)
		}
		if payload.HostConfig.Privileged || !slices.Equal(payload.HostConfig.CapDrop, []string{"ALL"}) ||
			!slices.Contains(payload.HostConfig.SecurityOpt, "no-new-privileges:true") ||
			payload.HostConfig.Memory != 512*1024*1024 || payload.HostConfig.MemorySwap != 512*1024*1024 ||
			payload.HostConfig.NetworkMode != wantNet {
			t.Fatalf("payload %d hardening/network mismatch: %+v", i, payload.HostConfig)
		}
		if payload.Labels[LabelManaged] != "true" || payload.Labels[LabelKind] != KindService ||
			payload.Labels[LabelClient] != "client-a" || payload.Labels[LabelSession] != "sess-1" {
			t.Fatalf("payload %d bad labels: %v", i, payload.Labels)
		}
		ep := payload.NetworkingConfig.EndpointsConfig[wantNet]
		if len(ep.Aliases) != 1 || ep.Aliases[0] != payload.Labels[LabelService] {
			t.Fatalf("payload %d bad aliases: %+v", i, ep)
		}
		if len(payload.HostConfig.Mounts) != 0 {
			t.Fatalf("payload %d unexpected mounts when PersistData=false: %+v", i, payload.HostConfig.Mounts)
		}
	}
}

func TestStartServiceContainerPersistDataAndStopSessionServices(t *testing.T) {
	fd, cli := startFakeRuntimeDocker(t)
	fd.execHandler = func(_ string, _ []string) (string, string, int) { return "ok", "", 0 }
	ctx := context.Background()

	res, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "client-a"})
	if err != nil {
		t.Fatalf("EnsureClientResources: %v", err)
	}

	// Start a KindSession container for sess-a to verify StopSessionServices leaves it untouched.
	sessCont, err := cli.StartSessionContainer(ctx, SessionContainerSpec{
		SessionID: "sess-a", ClientID: "client-a", Harness: "claude", Image: "img:1",
		ClientRoot: realTempDir(t), NetworkName: res.NetworkName,
		LoginVolume: res.LoginVolumes["claude"], CacheVolume: res.CacheVolume,
		Limits: SessionLimits{MemoryMB: 256, CPUs: 1, PIDs: 64},
	})
	if err != nil {
		t.Fatalf("StartSessionContainer: %v", err)
	}

	svcA, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{
		SessionID: "sess-a", ClientID: "client-a", Name: "db", Kind: ServicePostgres, PersistData: true,
	})
	if err != nil {
		t.Fatalf("StartServiceContainer(sess-a): %v", err)
	}
	if err := cli.ConnectSessionServiceNetwork(ctx, sessCont.ID, "client-a", "sess-a"); err != nil {
		t.Fatalf("ConnectSessionServiceNetwork(first): %v", err)
	}
	if err := cli.ConnectSessionServiceNetwork(ctx, sessCont.ID, "client-a", "sess-a"); err != nil {
		t.Fatalf("ConnectSessionServiceNetwork(idempotent): %v", err)
	}
	svcB, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{
		SessionID: "sess-b", ClientID: "client-a", Name: "db", Kind: ServiceMySQL, PersistData: false,
	})
	if err != nil {
		t.Fatalf("StartServiceContainer(sess-b): %v", err)
	}

	if err := cli.StopSessionServices(ctx, "sess-a"); err != nil {
		t.Fatalf("StopSessionServices(sess-a): %v", err)
	}
	fd.mu.Lock()
	if _, exists := fd.containers[svcA.ID]; exists {
		t.Fatalf("service container %s for sess-a was not removed", svcA.ID)
	}
	if _, exists := fd.containers[sessCont.ID]; !exists {
		t.Fatalf("session container %s must not be removed by StopSessionServices", sessCont.ID)
	}
	if _, exists := fd.containers[svcB.ID]; !exists {
		t.Fatalf("service container %s for sess-b should not be removed", svcB.ID)
	}
	if _, exists := fd.nets["acf-svc-net-client-a-sess-a"]; exists {
		t.Fatalf("session private network for sess-a should be removed")
	}
	if _, exists := fd.nets["acf-svc-net-client-a-sess-b"]; !exists {
		t.Fatalf("session private network for sess-b should remain")
	}
	if !strings.Contains(fd.lastDeleteQuery, "v=false") {
		t.Fatalf("expected PersistData=true force remove with v=false, got %q", fd.lastDeleteQuery)
	}
	volA, ok := fd.vols["acf-svc-client-a-db"]
	if !ok || volA.Labels[LabelService] != "db" {
		t.Fatalf("persistent volume should be preserved with service label: ok=%t vol=%+v", ok, volA)
	}
	fd.mu.Unlock()

	if err := cli.StopSessionServices(ctx, "sess-b"); err != nil {
		t.Fatalf("StopSessionServices(sess-b): %v", err)
	}
	fd.mu.Lock()
	defer fd.mu.Unlock()
	if !strings.Contains(fd.lastDeleteQuery, "v=true") {
		t.Fatalf("expected PersistData=false force remove with v=true, got %q", fd.lastDeleteQuery)
	}
}

func TestConnectSessionServiceNetworkRefusesForeignOrUnmanaged(t *testing.T) {
	_, cli := startFakeRuntimeDocker(t)
	ctx := context.Background()

	resA, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "client-a"})
	if err != nil {
		t.Fatalf("EnsureClientResources(client-a): %v", err)
	}
	resB, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "client-b"})
	if err != nil {
		t.Fatalf("EnsureClientResources(client-b): %v", err)
	}

	contA, err := cli.StartSessionContainer(ctx, SessionContainerSpec{
		SessionID: "sess-a1", ClientID: "client-a", Harness: "claude", Image: "img:1",
		ClientRoot: realTempDir(t), NetworkName: resA.NetworkName,
		LoginVolume: resA.LoginVolumes["claude"], CacheVolume: resA.CacheVolume,
		Limits: SessionLimits{MemoryMB: 256, CPUs: 1, PIDs: 64},
	})
	if err != nil {
		t.Fatalf("StartSessionContainer(a1): %v", err)
	}
	contB, err := cli.StartSessionContainer(ctx, SessionContainerSpec{
		SessionID: "sess-b1", ClientID: "client-b", Harness: "claude", Image: "img:1",
		ClientRoot: realTempDir(t), NetworkName: resB.NetworkName,
		LoginVolume: resB.LoginVolumes["claude"], CacheVolume: resB.CacheVolume,
		Limits: SessionLimits{MemoryMB: 256, CPUs: 1, PIDs: 64},
	})
	if err != nil {
		t.Fatalf("StartSessionContainer(b1): %v", err)
	}
	svcA, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{
		SessionID: "sess-a1", ClientID: "client-a", Name: "db", Kind: ServicePostgres,
	})
	if err != nil {
		t.Fatalf("StartServiceContainer: %v", err)
	}

	if err := cli.ConnectSessionServiceNetwork(ctx, "../bad", "client-a", "sess-a1"); !errors.Is(err, ErrInvalidResourceSpec) {
		t.Fatalf("invalid container id: got %v, want ErrInvalidResourceSpec", err)
	}

	// Foreign session (same client), foreign client, service container (wrong kind), and missing container must all fail.
	for _, tc := range []struct {
		name, cid, client, sess string
	}{
		{"foreign session same client", contA.ID, "client-a", "sess-a2"},
		{"foreign client", contB.ID, "client-a", "sess-a1"},
		{"wrong kind (service)", svcA.ID, "client-a", "sess-a1"},
		{"missing container", "nonexistent", "client-a", "sess-a1"},
	} {
		if err := cli.ConnectSessionServiceNetwork(ctx, tc.cid, tc.client, tc.sess); !errors.Is(err, ErrResourceDrift) {
			t.Fatalf("%s: got %v, want ErrResourceDrift", tc.name, err)
		}
	}
}

func TestStartServiceContainerFailsClosed(t *testing.T) {
	ctx := context.Background()

	t.Run("invalid specs", func(t *testing.T) {
		_, cli := startFakeRuntimeDocker(t)
		badSpecs := []ServiceContainerSpec{
			{SessionID: "../bad", ClientID: "c1", Name: "db", Kind: ServicePostgres},
			{SessionID: "s1", ClientID: "bad/id", Name: "db", Kind: ServicePostgres},
			{SessionID: "s1", ClientID: "c1", Name: "Bad_Name", Kind: ServicePostgres},
			{SessionID: "s1", ClientID: "c1", Name: "db", Kind: "redis"},
			{SessionID: "s1", ClientID: "c1", Name: "db", Kind: ServicePostgres, User: "0:0"},
			{SessionID: "s1", ClientID: "c1", Name: "db", Kind: ServicePostgres, MemoryMB: 2},
			{SessionID: "s1", ClientID: "c1", Name: "db", Kind: ServicePostgres, PIDs: -1},
			{SessionID: "s1", ClientID: "c1", Name: "db", Kind: ServicePostgres, Env: map[string]string{"1BAD": "v"}},
			{SessionID: "s1", ClientID: "c1", Name: "db", Kind: ServicePostgres, Env: map[string]string{"OK": "bad\nval"}},
		}
		for i, sp := range badSpecs {
			if _, err := cli.StartServiceContainer(ctx, sp); !errors.Is(err, ErrInvalidResourceSpec) {
				t.Fatalf("case %d: got err=%v, want ErrInvalidResourceSpec", i, err)
			}
		}
	})

	t.Run("shared client network or drifted session network refused", func(t *testing.T) {
		fd, cli := startFakeRuntimeDocker(t)
		setupClientNet(t, fd, "c1")
		_, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{
			SessionID: "s1", ClientID: "c1", Name: "db", Kind: ServicePostgres, NetworkName: "acf-net-c1",
		})
		if !errors.Is(err, ErrServiceFailed) || !errors.Is(err, ErrResourceDrift) {
			t.Fatalf("shared client net: got %v, want ErrServiceFailed + ErrResourceDrift", err)
		}

		fd.mu.Lock()
		fd.nets["acf-svc-net-c1-s1"] = networkObj{
			ID: "net-s1", Name: "acf-svc-net-c1-s1", Driver: "bridge", Internal: false,
			Labels: map[string]string{LabelManaged: "true", LabelKind: KindSessionPrivate, LabelClient: "c1", LabelSession: "s1"},
		}
		fd.mu.Unlock()
		_, err = cli.StartServiceContainer(ctx, ServiceContainerSpec{
			SessionID: "s1", ClientID: "c1", Name: "db", Kind: ServicePostgres,
		})
		if !errors.Is(err, ErrServiceFailed) || !errors.Is(err, ErrResourceDrift) {
			t.Fatalf("non-internal net: got %v, want ErrServiceFailed + ErrResourceDrift", err)
		}
	})

	t.Run("persistent volume LabelService drift refused", func(t *testing.T) {
		fd, cli := startFakeRuntimeDocker(t)
		fd.mu.Lock()
		fd.vols["acf-svc-c1-db"] = volumeObj{
			Name: "acf-svc-c1-db",
			Labels: map[string]string{
				LabelManaged: "true", LabelKind: KindService, LabelClient: "c1", LabelService: "other-db",
			},
		}
		fd.mu.Unlock()
		_, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{
			SessionID: "s1", ClientID: "c1", Name: "db", Kind: ServicePostgres, PersistData: true,
		})
		if !errors.Is(err, ErrServiceFailed) || !errors.Is(err, ErrResourceDrift) {
			t.Fatalf("volume drift: got %v, want ErrServiceFailed + ErrResourceDrift", err)
		}
	})

	t.Run("start failure cleans up and names service", func(t *testing.T) {
		fd, cli := startFakeRuntimeDocker(t)
		fd.failStart = true
		_, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{
			SessionID: "s1", ClientID: "c1", Name: "primary-db", Kind: ServicePostgres,
		})
		if !errors.Is(err, ErrServiceFailed) || !strings.Contains(err.Error(), "primary-db") {
			t.Fatalf("start failure: got %v, want ErrServiceFailed naming primary-db", err)
		}
		fd.mu.Lock()
		defer fd.mu.Unlock()
		if len(fd.containers) != 0 || !strings.Contains(fd.lastDeleteQuery, "v=true") {
			t.Fatalf("expected failed container cleanup with v=true, remaining=%d query=%q", len(fd.containers), fd.lastDeleteQuery)
		}
	})

	t.Run("healthcheck failure cleans up and names service", func(t *testing.T) {
		fd, cli := startFakeRuntimeDocker(t)
		fd.execHandler = func(_ string, _ []string) (string, string, int) {
			return "", "pg_isready: no response", 1
		}
		_, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{
			SessionID: "s1", ClientID: "c1", Name: "auth-db", Kind: ServicePostgres, HealthTimeout: 50 * time.Millisecond,
		})
		if !errors.Is(err, ErrServiceFailed) || !strings.Contains(err.Error(), "auth-db") || !strings.Contains(err.Error(), "pg_isready: no response") {
			t.Fatalf("healthcheck failure: got %v, want ErrServiceFailed naming auth-db and preserving stderr", err)
		}
		fd.mu.Lock()
		defer fd.mu.Unlock()
		if len(fd.containers) != 0 || !strings.Contains(fd.lastDeleteQuery, "v=true") {
			t.Fatalf("expected unhealthy container cleanup with v=true, remaining=%d query=%q", len(fd.containers), fd.lastDeleteQuery)
		}
	})
}

func TestStopSessionServicesValidation(t *testing.T) {
	_, cli := startFakeRuntimeDocker(t)
	if err := cli.StopSessionServices(context.Background(), "../bad"); !errors.Is(err, ErrInvalidResourceSpec) {
		t.Fatalf("got %v, want ErrInvalidResourceSpec", err)
	}
	if err := cli.StopSessionServices(context.Background(), "sess-none"); err != nil {
		t.Fatalf("StopSessionServices(sess-none): %v", err)
	}
}

func TestStartServiceContainerPullsMissingImageOn404(t *testing.T) {
	var createCalls int
	var pullFrom, pullTag string
	labels := map[string]string{
		LabelManaged: "true", LabelKind: KindService, LabelClient: "c1", LabelSession: "s1", LabelService: "db",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/networks/acf-svc-net-c1-s1":
			_ = json.NewEncoder(w).Encode(networkObj{
				ID: "net-1", Name: "acf-svc-net-c1-s1", Driver: "bridge", Internal: true,
				Labels: map[string]string{LabelManaged: "true", LabelKind: KindSessionPrivate, LabelClient: "c1", LabelSession: "s1"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
			createCalls++
			if createCalls == 1 {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image: postgres:16-alpine"})
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(idResp{ID: "cid-db"})
		case r.Method == http.MethodPost && r.URL.Path == "/images/create":
			pullFrom = r.URL.Query().Get("fromImage")
			pullTag = r.URL.Query().Get("tag")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{\"status\":\"Pulling\"}\n{\"status\":\"Downloaded\"}\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/containers/cid-db/start":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/containers/cid-db/json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "cid-db", "Name": "/acf-svc-c1-s1-db",
				"State":  map[string]any{"Running": true, "Status": "running"},
				"Config": map[string]any{"Labels": labels},
				"NetworkSettings": map[string]any{
					"Networks": map[string]any{"acf-svc-net-c1-s1": map[string]any{"IPAddress": "172.23.0.2"}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/containers/cid-db/exec":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(idResp{ID: "exec-1"})
		case r.Method == http.MethodPost && r.URL.Path == "/exec/exec-1/start":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/exec/exec-1/json":
			_ = json.NewEncoder(w).Encode(map[string]any{"Running": false, "ExitCode": 0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli, err := NewEngineClient(EngineInfo{SocketPath: "tcp://" + strings.TrimPrefix(srv.URL, "http://")})
	if err != nil {
		t.Fatal(err)
	}
	info, err := cli.StartServiceContainer(context.Background(), ServiceContainerSpec{
		SessionID: "s1", ClientID: "c1", Name: "db", Kind: ServicePostgres,
	})
	if err != nil {
		t.Fatalf("StartServiceContainer: %v", err)
	}
	if createCalls != 2 || pullFrom != "postgres" || pullTag != "16-alpine" {
		t.Fatalf("expected pull postgres:16-alpine and retry create, got createCalls=%d from=%q tag=%q", createCalls, pullFrom, pullTag)
	}
	if !info.Running || info.ServiceName != "db" {
		t.Fatalf("expected running db service, got %+v", info)
	}
}

func TestStartServiceContainerPullErrorsAndUnrecovered404(t *testing.T) {
	cases := []struct {
		name     string
		pullCode int
		pullBody string
		wantMsg  string
	}{
		{"stream_error", http.StatusOK, "{\"status\":\"Pulling\"}\n{\"error\":\"manifest unknown\"}\n", "manifest unknown"},
		{"http_error", http.StatusInternalServerError, "{\"message\":\"registry unreachable\"}", "registry unreachable"},
		{"unrecovered_404", http.StatusOK, "{\"status\":\"ok\"}\n", "No such image: postgres:16-alpine"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/networks/acf-svc-net-c1-s1":
					_ = json.NewEncoder(w).Encode(networkObj{
						ID: "net-1", Name: "acf-svc-net-c1-s1", Driver: "bridge", Internal: true,
						Labels: map[string]string{LabelManaged: "true", LabelKind: KindSessionPrivate, LabelClient: "c1", LabelSession: "s1"},
					})
				case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image: postgres:16-alpine"})
				case r.Method == http.MethodPost && r.URL.Path == "/images/create":
					w.WriteHeader(tc.pullCode)
					_, _ = w.Write([]byte(tc.pullBody))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			cli, err := NewEngineClient(EngineInfo{SocketPath: "tcp://" + strings.TrimPrefix(srv.URL, "http://")})
			if err != nil {
				t.Fatal(err)
			}
			_, err = cli.StartServiceContainer(context.Background(), ServiceContainerSpec{
				SessionID: "s1", ClientID: "c1", Name: "auth-db", Kind: ServicePostgres,
			})
			if !errors.Is(err, ErrServiceFailed) || !strings.Contains(err.Error(), "auth-db") || !strings.Contains(err.Error(), tc.wantMsg) || strings.Contains(err.Error(), "<nil>") {
				t.Fatalf("expected ErrServiceFailed naming auth-db and %q (no <nil>), got %v", tc.wantMsg, err)
			}
		})
	}
}

func TestCleanupOrphanSessionResources(t *testing.T) {
	fd, cli := startFakeRuntimeDocker(t)
	fd.mu.Lock()
	var svcOrphan, cmpOrphan, svcLive containerInspectObj
	svcOrphan.ID, svcOrphan.Name = "svc-orphan", "/acf-svc-orphan"
	svcOrphan.State.Running = true
	svcOrphan.Config.Labels = map[string]string{LabelManaged: "true", LabelKind: KindService, LabelSession: "dead-sess"}
	svcOrphan.HostConfig.Mounts = []mountSpec{{Type: "volume", Source: "acf-svc-c1-pg"}}
	fd.containers["svc-orphan"] = &fakeContainer{obj: svcOrphan}

	cmpOrphan.ID, cmpOrphan.Name = "cmp-orphan", "/acf-cmp-orphan"
	cmpOrphan.State.Running = true
	cmpOrphan.Config.Labels = map[string]string{LabelManaged: "true", LabelKind: KindCompose, LabelSession: "dead-sess"}
	fd.containers["cmp-orphan"] = &fakeContainer{obj: cmpOrphan}

	svcLive.ID, svcLive.Name = "svc-live", "/acf-svc-live"
	svcLive.State.Running = true
	svcLive.Config.Labels = map[string]string{LabelManaged: "true", LabelKind: KindService, LabelSession: "live-sess"}
	fd.containers["svc-live"] = &fakeContainer{obj: svcLive}

	fd.nets["acf-svc-net-c1-dead"] = networkObj{
		ID: "net-dead", Name: "acf-svc-net-c1-dead", Driver: "bridge", Internal: true,
		Labels: map[string]string{LabelManaged: "true", LabelKind: KindSessionPrivate, LabelSession: "dead-sess"},
	}
	fd.nets["acf-svc-net-c1-live"] = networkObj{
		ID: "net-live", Name: "acf-svc-net-c1-live", Driver: "bridge", Internal: true,
		Labels: map[string]string{LabelManaged: "true", LabelKind: KindSessionPrivate, LabelSession: "live-sess"},
	}
	fd.vols["acf-cmp-c1-dead-data"] = volumeObj{
		Name:   "acf-cmp-c1-dead-data",
		Labels: map[string]string{LabelManaged: "true", LabelKind: KindCompose, LabelSession: "dead-sess"},
	}
	fd.vols["acf-svc-c1-pg"] = volumeObj{
		Name:   "acf-svc-c1-pg",
		Labels: map[string]string{LabelManaged: "true", LabelKind: KindService, LabelClient: "c1"},
	}
	fd.vols["acf-cache-c1"] = volumeObj{
		Name:   "acf-cache-c1",
		Labels: map[string]string{LabelManaged: "true", LabelKind: KindCache, LabelClient: "c1"},
	}
	fd.mu.Unlock()

	remCtrs, remNets, err := cli.CleanupOrphanSessionResources(context.Background(), map[string]bool{"live-sess": true})
	if err != nil {
		t.Fatalf("CleanupOrphanSessionResources: %v", err)
	}
	slices.Sort(remCtrs)
	if !slices.Equal(remCtrs, []string{"cmp-orphan", "svc-orphan"}) {
		t.Fatalf("removed containers = %v, want [cmp-orphan svc-orphan]", remCtrs)
	}
	if !slices.Equal(remNets, []string{"acf-svc-net-c1-dead"}) {
		t.Fatalf("removed networks = %v, want [acf-svc-net-c1-dead]", remNets)
	}
	fd.mu.Lock()
	defer fd.mu.Unlock()
	if _, ok := fd.containers["svc-live"]; !ok {
		t.Fatal("live service container should be preserved")
	}
	if _, ok := fd.nets["acf-svc-net-c1-live"]; !ok {
		t.Fatal("live session private network should be preserved")
	}
	if _, ok := fd.vols["acf-cmp-c1-dead-data"]; ok {
		t.Fatal("orphan compose volume should be removed")
	}
	if _, ok := fd.vols["acf-svc-c1-pg"]; !ok {
		t.Fatal("persistent service volume must be preserved")
	}
	if _, ok := fd.vols["acf-cache-c1"]; !ok {
		t.Fatal("client cache volume must be preserved")
	}
}
