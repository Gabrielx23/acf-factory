package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func setupComposeTempRepo(t *testing.T) (string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "app", "Dockerfile"), []byte("FROM alpine:3.20\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, repo
}

func TestParseAndValidateComposeAllowlistAndSanitization(t *testing.T) {
	clientRoot, repoDir := setupComposeTempRepo(t)
	composeYAML := `
version: "3.9"
services:
  api:
    build:
      context: ./app
      dockerfile: Dockerfile
    depends_on:
      - db
    environment:
      APP_ENV: test
    ports:
      - "127.0.0.1:8080:8080"
    volumes:
      - ./app:/workspace:ro
      - pgdata:/var/lib/data
    user: "1000:1000"
  db:
    image: postgres:16-alpine
    environment:
      - POSTGRES_PASSWORD=secret
    volumes:
      - pgdata:/var/lib/postgresql/data
volumes:
  pgdata: {}
`
	stack, err := ParseAndValidateCompose([]byte(composeYAML), ComposeStackSpec{
		ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir, AllowedHostPorts: []int{8080},
	})
	if err != nil {
		t.Fatalf("ParseAndValidateCompose: %v", err)
	}
	if len(stack.Services) != 2 || stack.Services[0].Name != "db" || stack.Services[1].Name != "api" {
		t.Fatalf("unexpected service order: %+v", stack.Services)
	}
	api := stack.Services[1]
	if api.BuildContext != filepath.Join(repoDir, "app") || api.Dockerfile != filepath.Join(repoDir, "app", "Dockerfile") {
		t.Fatalf("unexpected build paths: ctx=%q df=%q", api.BuildContext, api.Dockerfile)
	}
	if len(api.Ports) != 1 || api.Ports[0].HostPort != 8080 || api.Ports[0].HostIP != "127.0.0.1" {
		t.Fatalf("unexpected ports: %+v", api.Ports)
	}
	if len(api.Mounts) != 2 || api.Mounts[0].Type != "bind" || !api.Mounts[0].ReadOnly ||
		api.Mounts[1].Type != "volume" || api.Mounts[1].Source != "acf-cmp-client-a-sess-1-pgdata" {
		t.Fatalf("unexpected mounts: %+v", api.Mounts)
	}
}

func TestParseAndValidateComposeRejectsUnsafeDirectives(t *testing.T) {
	clientRoot, repoDir := setupComposeTempRepo(t)
	outsideDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	symEscape := filepath.Join(repoDir, "escape-link")
	if err := os.Symlink(outsideDir, symEscape); err != nil {
		t.Fatal(err)
	}
	danglingSym := filepath.Join(repoDir, "dangling-link")
	if err := os.Symlink(filepath.Join(outsideDir, "nonexistent"), danglingSym); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		yaml string
	}{
		{"privileged", "services:\n  app:\n    image: alpine\n    privileged: true\n"},
		{"cap_add", "services:\n  app:\n    image: alpine\n    cap_add:\n      - NET_ADMIN\n"},
		{"security_opt_seccomp", "services:\n  app:\n    image: alpine\n    security_opt:\n      - seccomp:unconfined\n"},
		{"network_mode_host", "services:\n  app:\n    image: alpine\n    network_mode: host\n"},
		{"pid_host", "services:\n  app:\n    image: alpine\n    pid: host\n"},
		{"ipc_host", "services:\n  app:\n    image: alpine\n    ipc: host\n"},
		{"uts_host", "services:\n  app:\n    image: alpine\n    uts: host\n"},
		{"userns_host", "services:\n  app:\n    image: alpine\n    userns_mode: host\n"},
		{"devices", "services:\n  app:\n    image: alpine\n    devices:\n      - /dev/fuse:/dev/fuse\n"},
		{"volumes_from", "services:\n  app:\n    image: alpine\n    volumes_from:\n      - other\n"},
		{"docker_sock_bind", "services:\n  app:\n    image: alpine\n    volumes:\n      - /var/run/docker.sock:/var/run/docker.sock\n"},
		{"host_bind_outside_root", "services:\n  app:\n    image: alpine\n    volumes:\n      - /etc:/host-etc:ro\n"},
		{"host_bind_symlink_escape", "services:\n  app:\n    image: alpine\n    volumes:\n      - ./escape-link:/data\n"},
		{"host_bind_dangling_symlink_escape", "services:\n  app:\n    image: alpine\n    volumes:\n      - ./dangling-link:/data\n"},
		{"unlisted_host_port", "services:\n  app:\n    image: alpine\n    ports:\n      - \"9090:80\"\n"},
		{"wildcard_host_ip", "services:\n  app:\n    image: alpine\n    ports:\n      - \"0.0.0.0:8080:80\"\n"},
		{"build_escape", "services:\n  app:\n    build: ../../outside\n"},
		{"build_symlink_escape", "services:\n  app:\n    build: ./escape-link\n"},
		{"root_user", "services:\n  app:\n    image: alpine\n    user: root\n"},
		{"unknown_key", "services:\n  app:\n    image: alpine\n    extra_hosts:\n      - host.docker.internal:host-gateway\n"},
		{"disallowed_restart_key", "services:\n  app:\n    image: alpine\n    restart: always\n"},
		{"dep_cycle", "services:\n  a:\n    image: alpine\n    depends_on: [b]\n  b:\n    image: alpine\n    depends_on: [a]\n"},
		{"external_vol_map", "services:\n  app:\n    image: alpine\nvolumes:\n  data:\n    external:\n      name: host-vol\n"},
		{"external_vol_str", "services:\n  app:\n    image: alpine\nvolumes:\n  data:\n    external: \"true\"\n"},
		{"external_net_str", "services:\n  app:\n    image: alpine\nnetworks:\n  net:\n    external: \"true\"\n"},
		{"long_vol_unknown_key", "services:\n  app:\n    image: alpine\n    volumes:\n      - {type: bind, source: ./app, target: /data, consistency: cached}\n"},
		{"long_vol_tmpfs", "services:\n  app:\n    image: alpine\n    volumes:\n      - {type: tmpfs, source: tmp, target: /tmp}\n"},
		{"long_vol_nonbool_ro", "services:\n  app:\n    image: alpine\n    volumes:\n      - {type: bind, source: ./app, target: /data, read_only: \"yes\"}\n"},
		{"long_vol_undeclared", "services:\n  app:\n    image: alpine\n    volumes:\n      - {type: volume, source: undeclared, target: /data}\n"},
		{"short_vol_undeclared", "services:\n  app:\n    image: alpine\n    volumes:\n      - undeclared:/var/data\n"},
		{"port_empty_host", "services:\n  app:\n    image: alpine\n    ports:\n      - \":80\"\n"},
		{"port_zero_host", "services:\n  app:\n    image: alpine\n    ports:\n      - \"0:80\"\n"},
		{"port_wildcard_empty_host", "services:\n  app:\n    image: alpine\n    ports:\n      - \"0.0.0.0::80\"\n"},
		{"long_port_range", "services:\n  app:\n    image: alpine\n    ports:\n      - {target: 80, published: \"8080-8085\"}\n"},
		{"long_port_unknown_key", "services:\n  app:\n    image: alpine\n    ports:\n      - {target: 80, published: 8080, mode: host}\n"},
		{"build_nonstring_context", "services:\n  app:\n    build:\n      context: 123\n"},
		{"yaml_tabs", "services:\n\tapp:\n\t  image: alpine\n"},
		{"yaml_anchor", "services:\n  app: &app\n    image: alpine\n"},
		{"yaml_alias", "services:\n  app:\n    image: *base\n"},
		{"yaml_merge_space", "services:\n  app:\n    << : *base\n    image: alpine\n"},
		{"yaml_block_dup", "services:\n  app:\n    image: alpine\n    image: busybox\n"},
		{"yaml_inline_dup", "services:\n  app:\n    image: alpine\n    environment: {A: 1, A: 2}\n"},
		{"json_dup_key", `{"services":{"app":{"image":"alpine","image":"busybox"}}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseAndValidateCompose([]byte(tc.yaml), ComposeStackSpec{
				ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir, AllowedHostPorts: []int{8080},
			})
			if !errors.Is(err, ErrInvalidCompose) {
				t.Fatalf("expected ErrInvalidCompose for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestLoadComposeRejectsAutoDiscoveredSymlinkEscapeAndInvalidLimits(t *testing.T) {
	clientRoot, repoDir := setupComposeTempRepo(t)
	outsideDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "compose.yaml")
	if err := os.WriteFile(outsideFile, []byte("services:\n  app:\n    image: alpine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(repoDir, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAndValidateComposeStack(ComposeStackSpec{
		ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir,
	}); !errors.Is(err, ErrInvalidCompose) {
		t.Fatalf("expected ErrInvalidCompose for symlinked compose.yaml, got %v", err)
	}

	validJSON := `{"services":{"app":{"image":"alpine:3.20"}}}`
	if _, err := ParseAndValidateCompose([]byte(validJSON), ComposeStackSpec{
		ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir,
	}); err != nil {
		t.Fatalf("expected valid JSON compose to pass, got %v", err)
	}
	for _, badSpec := range []ComposeStackSpec{
		{ClientID: "client-a", SessionID: "sess-1", ClientRoot: "/", RepoDir: repoDir},
		{ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir, MemoryMB: -1},
		{ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir, PIDs: -1},
		{ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir, CPUs: math.NaN()},
	} {
		if _, err := ParseAndValidateCompose([]byte(validJSON), badSpec); !errors.Is(err, ErrInvalidCompose) {
			t.Fatalf("expected ErrInvalidCompose for spec %+v, got %v", badSpec, err)
		}
	}
}

func TestStartStopAndRebuildComposeStack(t *testing.T) {
	clientRoot, repoDir := setupComposeTempRepo(t)
	composeContent := `
services:
  web:
    build: ./app
    ports:
      - "8080:80"
    volumes:
      - data:/var/data
  redis:
    image: redis:7-alpine
volumes:
  data: {}
`
	if err := os.WriteFile(filepath.Join(repoDir, "compose.yaml"), []byte(composeContent), 0o644); err != nil {
		t.Fatal(err)
	}
	fd, cli := startFakeRuntimeDocker(t)
	var builtTags []string
	var buildEnvs [][]string
	spec := ComposeStackSpec{
		ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir, AllowedHostPorts: []int{8080},
		Exec: func(_ context.Context, _ string, env []string, _ string, args ...string) ([]byte, error) {
			buildEnvs = append(buildEnvs, env)
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "-t" {
					builtTags = append(builtTags, args[i+1])
				}
			}
			return []byte("built"), nil
		},
	}

	ctx := context.Background()
	info, err := cli.StartComposeStack(ctx, spec)
	if err != nil {
		t.Fatalf("StartComposeStack: %v", err)
	}
	wantNet := "acf-svc-net-client-a-sess-1"
	if info.NetworkName != wantNet || len(info.Services) != 2 || len(builtTags) != 1 {
		t.Fatalf("unexpected stack info: %+v built=%v", info, builtTags)
	}
	if len(buildEnvs) != 1 || !slices.Contains(buildEnvs[0], "DOCKER_HOST=unix://"+cli.info.SocketPath) {
		t.Fatalf("expected DOCKER_HOST=unix://%s in build env, got %v", cli.info.SocketPath, buildEnvs)
	}
	wantVol := "acf-cmp-client-a-sess-1-data"
	if _, ok := fd.vols[wantVol]; !ok {
		t.Fatalf("expected compose volume %q to be created", wantVol)
	}
	netObj := fd.nets[wantNet]
	if !netObj.Internal || netObj.Labels[LabelKind] != KindSessionPrivate {
		t.Fatalf("expected internal private network, got %+v", netObj)
	}
	for _, cname := range []string{"acf-cmp-client-a-sess-1-web", "acf-cmp-client-a-sess-1-redis"} {
		fd.mu.Lock()
		_, rec := fd.findContainerLocked(cname)
		fd.mu.Unlock()
		if rec == nil {
			t.Fatalf("expected container %q in fake docker", cname)
		}
		var payload struct {
			HostConfig struct {
				Privileged  bool
				CapDrop     []string
				SecurityOpt []string
				NetworkMode string
			}
		}
		if err := json.Unmarshal([]byte(rec.createRaw), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.HostConfig.Privileged || !slices.Equal(payload.HostConfig.CapDrop, []string{"ALL"}) ||
			!slices.Equal(payload.HostConfig.SecurityOpt, []string{"no-new-privileges:true"}) ||
			payload.HostConfig.NetworkMode != wantNet {
			t.Fatalf("unexpected hardening on %s: %+v", cname, payload.HostConfig)
		}
	}

	rebuilt, err := cli.RebuildComposeService(ctx, spec, "web")
	if err != nil || !rebuilt.Running || len(builtTags) != 2 {
		t.Fatalf("RebuildComposeService: info=%+v err=%v built=%v", rebuilt, err, builtTags)
	}
	if err := cli.StopComposeStack(ctx, "client-a", "sess-1"); err != nil {
		t.Fatalf("StopComposeStack: %v", err)
	}
	if _, ok := fd.nets[wantNet]; ok {
		t.Fatalf("expected private network %q to be removed", wantNet)
	}
	if _, ok := fd.vols[wantVol]; ok {
		t.Fatalf("expected compose volume %q to be removed on stop", wantVol)
	}
}

func TestStartComposeStackRollbackOnFailure(t *testing.T) {
	clientRoot, repoDir := setupComposeTempRepo(t)
	composeContent := `
services:
  db:
    image: postgres:16-alpine
    volumes:
      - data:/var/lib/postgresql/data
  web:
    build: ./app
    depends_on: [db]
volumes:
  data: {}
`
	if err := os.WriteFile(filepath.Join(repoDir, "compose.yaml"), []byte(composeContent), 0o644); err != nil {
		t.Fatal(err)
	}
	fd, cli := startFakeRuntimeDocker(t)
	spec := ComposeStackSpec{
		ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir,
		Exec: func(_ context.Context, _ string, _ []string, _ string, _ ...string) ([]byte, error) {
			return []byte("build failed"), errors.New("exit 1")
		},
	}
	if _, err := cli.StartComposeStack(context.Background(), spec); !errors.Is(err, ErrComposeFailed) {
		t.Fatalf("expected ErrComposeFailed, got %v", err)
	}
	if len(fd.containers) != 0 || len(fd.nets) != 0 || len(fd.vols) != 0 {
		t.Fatalf("expected full rollback on failure, remaining containers=%d nets=%d vols=%d", len(fd.containers), len(fd.nets), len(fd.vols))
	}
}

func TestRestartComposeService(t *testing.T) {
	var restarted bool
	var listFilters map[string][]string
	var order []string
	labels := map[string]string{
		LabelManaged: "true", LabelKind: KindCompose, LabelClient: "client-a", LabelSession: "sess-1", LabelService: "web",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
			raw, _ := url.QueryUnescape(r.URL.Query().Get("filters"))
			_ = json.Unmarshal([]byte(raw), &listFilters)
			_ = json.NewEncoder(w).Encode([]idResp{{ID: "cid-web"}})
		case r.Method == http.MethodPost && r.URL.Path == "/containers/cid-web/restart":
			order = append(order, "restart")
			restarted = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/containers/cid-web/json":
			order = append(order, "inspect")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":     "cid-web",
				"Name":   "/acf-cmp-client-a-sess-1-web",
				"State":  map[string]any{"Running": true, "Status": "running"},
				"Config": map[string]any{"Labels": labels},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tcpCli, err := NewEngineClient(EngineInfo{SocketPath: "tcp://" + strings.TrimPrefix(srv.URL, "http://")})
	if err != nil {
		t.Fatal(err)
	}
	info, err := tcpCli.RestartComposeService(context.Background(), "client-a", "sess-1", "web")
	if err != nil || !restarted || !info.Running || info.ServiceName != "web" {
		t.Fatalf("RestartComposeService: info=%+v restarted=%v err=%v", info, restarted, err)
	}
	wantFilters := []string{LabelManaged + "=true", LabelKind + "=" + KindCompose, LabelClient + "=client-a", LabelSession + "=sess-1", LabelService + "=web"}
	for _, wf := range wantFilters {
		if !slices.Contains(listFilters["label"], wf) {
			t.Fatalf("missing filter %q in %v", wf, listFilters["label"])
		}
	}
	if len(order) < 2 || order[0] != "inspect" || order[1] != "restart" {
		t.Fatalf("expected inspect before restart, got %v", order)
	}
	if info.Labels[LabelService] != "web" {
		t.Fatalf("expected labels populated on ComposeServiceInfo, got %+v", info.Labels)
	}

	// Verify label mismatch before /restart fails closed.
	restarted = false
	labels[LabelSession] = "other-sess"
	if _, err := tcpCli.RestartComposeService(context.Background(), "client-a", "sess-1", "web"); !errors.Is(err, ErrComposeFailed) || restarted {
		t.Fatalf("expected ErrComposeFailed without restart on label mismatch, got err=%v restarted=%v", err, restarted)
	}
}

func TestStartComposeStackRejectsCrossSessionVolumeCollision(t *testing.T) {
	clientRoot, repoDir := setupComposeTempRepo(t)
	composeContent := `
services:
  db:
    image: postgres:16-alpine
    volumes:
      - data:/var/lib/postgresql/data
volumes:
  data: {}
`
	if err := os.WriteFile(filepath.Join(repoDir, "compose.yaml"), []byte(composeContent), 0o600); err != nil {
		t.Fatal(err)
	}
	fd, cli := startFakeRuntimeDocker(t)
	collidingVol := "acf-cmp-client-a-sess-1-data"
	otherClientNet := "acf-svc-net-client-b-sess-1"
	fd.mu.Lock()
	fd.vols[collidingVol] = volumeObj{
		Name: collidingVol,
		Labels: map[string]string{
			LabelManaged: "true",
			LabelClient:  "client-a",
			LabelKind:    KindCompose,
			LabelSession: "other-sess",
		},
	}
	fd.nets[otherClientNet] = networkObj{
		ID:       otherClientNet,
		Name:     otherClientNet,
		Internal: true,
		Labels: map[string]string{
			LabelManaged: "true",
			LabelClient:  "client-b",
			LabelKind:    KindSessionPrivate,
			LabelSession: "sess-1",
		},
	}
	fd.mu.Unlock()

	_, err := cli.StartComposeStack(context.Background(), ComposeStackSpec{
		ClientID:   "client-a",
		SessionID:  "sess-1",
		ClientRoot: clientRoot,
		RepoDir:    repoDir,
	})
	if !errors.Is(err, ErrResourceDrift) || !errors.Is(err, ErrComposeFailed) {
		t.Fatalf("expected ErrComposeFailed + ErrResourceDrift on cross-session volume collision, got %v", err)
	}
	fd.mu.Lock()
	defer fd.mu.Unlock()
	if _, ok := fd.nets["acf-svc-net-client-a-sess-1"]; ok {
		t.Fatalf("expected client-a private network to be rolled back on volume failure")
	}
	if _, ok := fd.nets[otherClientNet]; !ok {
		t.Fatalf("expected other client's private network %q to remain untouched", otherClientNet)
	}
	if _, ok := fd.vols[collidingVol]; !ok {
		t.Fatalf("expected colliding volume %q owned by other-sess to remain untouched", collidingVol)
	}
}

func TestStartComposeStackPullsMissingImageOn404(t *testing.T) {
	clientRoot, repoDir := setupComposeTempRepo(t)
	if err := os.WriteFile(filepath.Join(repoDir, "compose.yaml"), []byte("services:\n  cache:\n    image: alpine:3.20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var createCalls int
	var pullFrom, pullTag string
	var createdID string
	labels := map[string]string{
		LabelManaged: "true", LabelKind: KindCompose, LabelClient: "client-a", LabelSession: "sess-1", LabelService: "cache",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/networks/acf-svc-net-client-a-sess-1":
			_ = json.NewEncoder(w).Encode(networkObj{
				ID: "net-1", Name: "acf-svc-net-client-a-sess-1", Driver: "bridge", Internal: true,
				Labels: map[string]string{LabelManaged: "true", LabelClient: "client-a", LabelKind: KindSessionPrivate, LabelSession: "sess-1"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
			createCalls++
			if createCalls == 1 {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image: alpine:3.20"})
				return
			}
			createdID = "cid-cache"
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(idResp{ID: createdID})
		case r.Method == http.MethodPost && r.URL.Path == "/images/create":
			pullFrom = r.URL.Query().Get("fromImage")
			pullTag = r.URL.Query().Get("tag")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{\"status\":\"Pulling from library/alpine\"}\n{\"status\":\"Status: Downloaded newer image\"}\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/containers/cid-cache/start":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/containers/cid-cache/json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": createdID, "Name": "/acf-cmp-client-a-sess-1-cache",
				"State":  map[string]any{"Running": true, "Status": "running"},
				"Config": map[string]any{"Labels": labels},
				"NetworkSettings": map[string]any{
					"Networks": map[string]any{"acf-svc-net-client-a-sess-1": map[string]any{"IPAddress": "172.22.0.2"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli, err := NewEngineClient(EngineInfo{SocketPath: "tcp://" + strings.TrimPrefix(srv.URL, "http://")})
	if err != nil {
		t.Fatal(err)
	}
	info, err := cli.StartComposeStack(context.Background(), ComposeStackSpec{
		ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir,
	})
	if err != nil {
		t.Fatalf("StartComposeStack: %v", err)
	}
	if createCalls != 2 || pullFrom != "alpine" || pullTag != "3.20" {
		t.Fatalf("expected pull alpine:3.20 and retry create, got createCalls=%d from=%q tag=%q", createCalls, pullFrom, pullTag)
	}
	if len(info.Services) != 1 || !info.Services[0].Running {
		t.Fatalf("expected running compose service, got %+v", info)
	}
}

func TestStartComposeStackPullErrorsFailClosedAndRollback(t *testing.T) {
	cases := []struct {
		name     string
		pullCode int
		pullBody string
		wantMsg  string
	}{
		{"stream_error", http.StatusOK, "{\"status\":\"Pulling\"}\n{\"error\":\"manifest unknown\"}\n", "manifest unknown"},
		{"http_error", http.StatusInternalServerError, "{\"message\":\"registry unreachable\"}", "registry unreachable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clientRoot, repoDir := setupComposeTempRepo(t)
			yml := "services:\n  db:\n    image: alpine:3.20\n    volumes:\n      - data:/data\nvolumes:\n  data: {}\n"
			if err := os.WriteFile(filepath.Join(repoDir, "compose.yaml"), []byte(yml), 0o600); err != nil {
				t.Fatal(err)
			}
			var netDeleted, volDeleted bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/networks":
					_ = json.NewEncoder(w).Encode([]networkObj{{
						ID: "net-1", Name: "acf-svc-net-client-a-sess-1", Driver: "bridge", Internal: true,
						Labels: map[string]string{LabelManaged: "true", LabelClient: "client-a", LabelKind: KindSessionPrivate, LabelSession: "sess-1"},
					}})
				case r.Method == http.MethodGet && r.URL.Path == "/networks/net-1":
					_ = json.NewEncoder(w).Encode(networkObj{
						ID: "net-1", Name: "acf-svc-net-client-a-sess-1", Driver: "bridge", Internal: true,
						Labels: map[string]string{LabelManaged: "true", LabelClient: "client-a", LabelKind: KindSessionPrivate, LabelSession: "sess-1"},
					})
				case r.Method == http.MethodGet && r.URL.Path == "/networks/acf-svc-net-client-a-sess-1":
					w.WriteHeader(http.StatusNotFound)
				case r.Method == http.MethodPost && r.URL.Path == "/networks/create":
					_ = json.NewEncoder(w).Encode(idResp{ID: "net-1"})
				case r.Method == http.MethodDelete && (r.URL.Path == "/networks/acf-svc-net-client-a-sess-1" || r.URL.Path == "/networks/net-1"):
					netDeleted = true
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodGet && r.URL.Path == "/volumes/acf-cmp-client-a-sess-1-data":
					w.WriteHeader(http.StatusNotFound)
				case r.Method == http.MethodPost && r.URL.Path == "/volumes/create":
					_ = json.NewEncoder(w).Encode(volumeObj{
						Name: "acf-cmp-client-a-sess-1-data",
						Labels: map[string]string{
							LabelManaged: "true", LabelClient: "client-a", LabelKind: KindCompose, LabelSession: "sess-1",
						},
					})
				case r.Method == http.MethodGet && r.URL.Path == "/volumes":
					_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": []volumeObj{{
						Name: "acf-cmp-client-a-sess-1-data",
						Labels: map[string]string{
							LabelManaged: "true", LabelClient: "client-a", LabelKind: KindCompose, LabelSession: "sess-1",
						},
					}}})
				case r.Method == http.MethodDelete && r.URL.Path == "/volumes/acf-cmp-client-a-sess-1-data":
					volDeleted = true
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
					_ = json.NewEncoder(w).Encode([]idResp{})
				case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image: alpine:3.20"})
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
			_, err = cli.StartComposeStack(context.Background(), ComposeStackSpec{
				ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir,
			})
			if !errors.Is(err, ErrComposeFailed) || !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("expected ErrComposeFailed containing %q, got %v", tc.wantMsg, err)
			}
			if !netDeleted || !volDeleted {
				t.Fatalf("expected rollback of network and volume, netDeleted=%v volDeleted=%v", netDeleted, volDeleted)
			}
		})
	}
}

func TestStartComposeStackUnrecovered404SurfacesErrorBody(t *testing.T) {
	clientRoot, repoDir := setupComposeTempRepo(t)
	if err := os.WriteFile(filepath.Join(repoDir, "compose.yaml"), []byte("services:\n  cache:\n    image: alpine:3.20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/networks/acf-svc-net-client-a-sess-1":
			_ = json.NewEncoder(w).Encode(networkObj{
				ID: "net-1", Name: "acf-svc-net-client-a-sess-1", Driver: "bridge", Internal: true,
				Labels: map[string]string{LabelManaged: "true", LabelClient: "client-a", LabelKind: KindSessionPrivate, LabelSession: "sess-1"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image: alpine:3.20"})
		case r.Method == http.MethodPost && r.URL.Path == "/images/create":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{\"status\":\"ok\"}\n"))
		case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
			_ = json.NewEncoder(w).Encode([]idResp{})
		case r.Method == http.MethodGet && r.URL.Path == "/volumes":
			_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": []volumeObj{}})
		case r.Method == http.MethodDelete && r.URL.Path == "/networks/acf-svc-net-client-a-sess-1":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli, err := NewEngineClient(EngineInfo{SocketPath: "tcp://" + strings.TrimPrefix(srv.URL, "http://")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = cli.StartComposeStack(context.Background(), ComposeStackSpec{
		ClientID: "client-a", SessionID: "sess-1", ClientRoot: clientRoot, RepoDir: repoDir,
	})
	if !errors.Is(err, ErrComposeFailed) || !strings.Contains(err.Error(), "No such image: alpine:3.20") || strings.Contains(err.Error(), "<nil>") {
		t.Fatalf("expected ErrComposeFailed with Docker HTTP body (no <nil>), got %v", err)
	}
}
