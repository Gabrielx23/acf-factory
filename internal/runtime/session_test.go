package runtime

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

type fakeExecRec struct {
	cmd      []string
	stdout   string
	stderr   string
	exitCode int
}

type fakeContainer struct {
	obj       containerInspectObj
	createRaw string
}

type fakeRuntimeDocker struct {
	mu                sync.Mutex
	vols              map[string]volumeObj
	nets              map[string]networkObj
	containers        map[string]*fakeContainer
	execs             map[string]*fakeExecRec
	execHandler       func(containerID string, cmd []string) (stdout, stderr string, exitCode int)
	memTotal          int64
	nextID            int
	failStart         bool
	skipConnectIP     bool
	execAlwaysRunning bool
	lastDeleteQuery   string
	lastListQuery     string
	extraListIDs      []string
	failListStatus    int
	failInspectID     string
	failInspectStatus int
	inspectHook       func(id string)
	execCalls         [][]string
	createdPayloads   []string
}

func startFakeRuntimeDocker(t *testing.T) (*fakeRuntimeDocker, *EngineClient) {
	t.Helper()
	fd := &fakeRuntimeDocker{
		vols:       map[string]volumeObj{},
		nets:       map[string]networkObj{},
		containers: map[string]*fakeContainer{},
		execs:      map[string]*fakeExecRec{},
		memTotal:   8 * 1024 * 1024 * 1024,
	}
	sock := filepath.Join(tempRoot(t), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen %s: %v", sock, err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(fd.serveHTTP)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	cli, err := NewEngineClient(EngineInfo{Kind: EngineDockerEngine, SocketPath: sock})
	if err != nil {
		t.Fatalf("NewEngineClient: %v", err)
	}
	return fd, cli
}

func encodeDockerFrame(streamType byte, payload []byte) []byte {
	if len(payload) == 0 {
		return nil
	}
	var hdr [8]byte
	hdr[0] = streamType
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(payload)))
	return append(hdr[:], payload...)
}

func (f *fakeRuntimeDocker) findContainerLocked(idOrName string) (string, *fakeContainer) {
	if c, ok := f.containers[idOrName]; ok {
		return idOrName, c
	}
	for k, c := range f.containers {
		if c.obj.ID == idOrName || strings.TrimPrefix(c.obj.Name, "/") == idOrName {
			return k, c
		}
	}
	return "", nil
}

func (f *fakeRuntimeDocker) serveHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/info":
		_ = json.NewEncoder(w).Encode(map[string]any{"MemTotal": f.memTotal})
	case r.Method == http.MethodGet && p == "/volumes":
		var filterMap map[string][]string
		if raw := r.URL.Query().Get("filters"); raw != "" {
			_ = json.Unmarshal([]byte(raw), &filterMap)
		}
		var out []volumeObj
		for _, v := range f.vols {
			if matchContainerLabels(v.Labels, filterMap["label"]) {
				out = append(out, v)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": out})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/volumes/"):
		if v, ok := f.vols[strings.TrimPrefix(p, "/volumes/")]; ok {
			_ = json.NewEncoder(w).Encode(v)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/volumes/"):
		name := strings.TrimPrefix(p, "/volumes/")
		if _, ok := f.vols[name]; ok {
			delete(f.vols, name)
			w.WriteHeader(http.StatusNoContent)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodPost && p == "/volumes/create":
		var v volumeObj
		_ = json.NewDecoder(r.Body).Decode(&v)
		f.vols[v.Name] = v
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(v)
	case r.Method == http.MethodGet && p == "/networks":
		var out []networkObj
		for _, n := range f.nets {
			out = append(out, n)
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/networks/"):
		key := strings.TrimPrefix(p, "/networks/")
		for _, n := range f.nets {
			if n.Name == key || n.ID == key {
				_ = json.NewEncoder(w).Encode(n)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/networks/"):
		key := strings.TrimPrefix(p, "/networks/")
		for name, n := range f.nets {
			if n.Name == key || n.ID == key {
				delete(f.nets, name)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPost && p == "/networks/create":
		var n networkObj
		_ = json.NewDecoder(r.Body).Decode(&n)
		f.nextID++
		n.ID = fmt.Sprintf("net-%d", f.nextID)
		f.nets[n.Name] = n
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": n.ID})
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/networks/") && strings.HasSuffix(p, "/connect"):
		netName := strings.TrimSuffix(strings.TrimPrefix(p, "/networks/"), "/connect")
		var body struct{ Container string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, fc := f.findContainerLocked(body.Container)
		if fc == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if fc.obj.NetworkSettings.Networks == nil {
			fc.obj.NetworkSettings.Networks = map[string]struct {
				NetworkID string `json:"NetworkID"`
				IPAddress string `json:"IPAddress"`
			}{}
		}
		if !f.skipConnectIP {
			f.nextID++
			fc.obj.NetworkSettings.Networks[netName] = struct {
				NetworkID string `json:"NetworkID"`
				IPAddress string `json:"IPAddress"`
			}{NetworkID: f.nets[netName].ID, IPAddress: fmt.Sprintf("172.28.0.%d", 10+f.nextID)}
		}
		if n, ok := f.nets[netName]; ok {
			if n.Containers == nil {
				n.Containers = map[string]any{}
			}
			n.Containers[fc.obj.ID] = map[string]any{}
			f.nets[netName] = n
		}
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/networks/") && strings.HasSuffix(p, "/disconnect"):
		netKey := strings.TrimSuffix(strings.TrimPrefix(p, "/networks/"), "/disconnect")
		var body struct{ Container string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, fc := f.findContainerLocked(body.Container); fc != nil {
			for name, n := range f.nets {
				if name == netKey || n.ID == netKey {
					delete(fc.obj.NetworkSettings.Networks, name)
					delete(n.Containers, fc.obj.ID)
					f.nets[name] = n
				}
			}
		}
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodGet && p == "/containers/json":
		f.lastListQuery = r.URL.RawQuery
		if f.failListStatus != 0 {
			w.WriteHeader(f.failListStatus)
			return
		}
		includeAll := r.URL.Query().Get("all") == "true"
		var filterMap map[string][]string
		if raw := r.URL.Query().Get("filters"); raw != "" {
			_ = json.Unmarshal([]byte(raw), &filterMap)
		}
		var out []map[string]string
		for _, fc := range f.containers {
			if !includeAll && !fc.obj.State.Running {
				continue
			}
			if !matchContainerLabels(fc.obj.Config.Labels, filterMap["label"]) {
				continue
			}
			out = append(out, map[string]string{"Id": fc.obj.ID})
		}
		for _, id := range f.extraListIDs {
			out = append(out, map[string]string{"Id": id})
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPost && p == "/containers/create":
		name := r.URL.Query().Get("name")
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Image      string
			User       string
			WorkingDir string
			Labels     map[string]string
			HostConfig struct {
				Privileged     bool
				ReadonlyRootfs bool
				CapDrop        []string
				CapAdd         []string
				SecurityOpt    []string
				Tmpfs          map[string]string
				Memory         int64
				MemorySwap     int64
				NanoCpus       int64
				PidsLimit      *int64
				NetworkMode    string
				PidMode        string
				IpcMode        string
				UTSMode        string
				UsernsMode     string
				Mounts         []mountSpec
			}
		}
		_ = json.Unmarshal(raw, &req)
		f.nextID++
		id := fmt.Sprintf("cid-%d", f.nextID)
		obj := containerInspectObj{ID: id, Name: "/" + name}
		obj.Config.Image = req.Image
		obj.Config.User = req.User
		obj.Config.Labels = req.Labels
		obj.HostConfig.Privileged = req.HostConfig.Privileged
		obj.HostConfig.ReadonlyRootfs = req.HostConfig.ReadonlyRootfs
		obj.HostConfig.CapDrop = req.HostConfig.CapDrop
		obj.HostConfig.CapAdd = req.HostConfig.CapAdd
		obj.HostConfig.SecurityOpt = req.HostConfig.SecurityOpt
		obj.HostConfig.Tmpfs = req.HostConfig.Tmpfs
		obj.HostConfig.Memory = req.HostConfig.Memory
		obj.HostConfig.MemorySwap = req.HostConfig.MemorySwap
		obj.HostConfig.NanoCpus = req.HostConfig.NanoCpus
		obj.HostConfig.PidsLimit = req.HostConfig.PidsLimit
		obj.HostConfig.NetworkMode = req.HostConfig.NetworkMode
		obj.HostConfig.PidMode = req.HostConfig.PidMode
		obj.HostConfig.IpcMode = req.HostConfig.IpcMode
		obj.HostConfig.UTSMode = req.HostConfig.UTSMode
		obj.HostConfig.UsernsMode = req.HostConfig.UsernsMode
		obj.HostConfig.Mounts = req.HostConfig.Mounts
		obj.State.Status = "created"
		obj.NetworkSettings.Networks = map[string]struct {
			NetworkID string `json:"NetworkID"`
			IPAddress string `json:"IPAddress"`
		}{}
		if req.HostConfig.NetworkMode != "" {
			obj.NetworkSettings.Networks[req.HostConfig.NetworkMode] = struct {
				NetworkID string `json:"NetworkID"`
				IPAddress string `json:"IPAddress"`
			}{NetworkID: f.nets[req.HostConfig.NetworkMode].ID, IPAddress: fmt.Sprintf("172.29.0.%d", 10+f.nextID)}
		}
		f.containers[id] = &fakeContainer{obj: obj, createRaw: string(raw)}
		f.createdPayloads = append(f.createdPayloads, string(raw))
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": id})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/json"):
		key := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json")
		if f.inspectHook != nil {
			f.inspectHook(key)
		}
		if f.failInspectStatus != 0 && (f.failInspectID == "" || f.failInspectID == key) {
			w.WriteHeader(f.failInspectStatus)
			return
		}
		if _, fc := f.findContainerLocked(key); fc != nil {
			_ = json.NewEncoder(w).Encode(fc.obj)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/start"):
		key := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/start")
		if f.failStart {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"start failure"}`))
			return
		}
		if _, fc := f.findContainerLocked(key); fc != nil {
			fc.obj.State.Running = true
			fc.obj.State.Status = "running"
			w.WriteHeader(http.StatusNoContent)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/stop"):
		key := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/stop")
		if _, fc := f.findContainerLocked(key); fc != nil {
			fc.obj.State.Running = false
			fc.obj.State.Status = "exited"
			w.WriteHeader(http.StatusNoContent)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/wait"):
		key := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/wait")
		if _, fc := f.findContainerLocked(key); fc != nil {
			fc.obj.State.Running = false
			fc.obj.State.Status = "exited"
			_ = json.NewEncoder(w).Encode(map[string]int{"StatusCode": 0})
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/containers/"):
		key := strings.TrimPrefix(p, "/containers/")
		f.lastDeleteQuery = r.URL.RawQuery
		if k, fc := f.findContainerLocked(key); fc != nil {
			delete(f.containers, k)
			w.WriteHeader(http.StatusNoContent)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/exec"):
		key := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/exec")
		var req struct{ Cmd []string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.nextID++
		eid := fmt.Sprintf("exec-%d", f.nextID)
		f.execCalls = append(f.execCalls, slices.Clone(req.Cmd))
		rec := &fakeExecRec{cmd: req.Cmd}
		if f.execHandler != nil {
			rec.stdout, rec.stderr, rec.exitCode = f.execHandler(key, req.Cmd)
		}
		f.execs[eid] = rec
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": eid})
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/exec/") && strings.HasSuffix(p, "/start"):
		eid := strings.TrimSuffix(strings.TrimPrefix(p, "/exec/"), "/start")
		rec, ok := f.execs[eid]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var buf bytes.Buffer
		buf.Write(encodeDockerFrame(1, []byte(rec.stdout)))
		buf.Write(encodeDockerFrame(2, []byte(rec.stderr)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/exec/") && strings.HasSuffix(p, "/json"):
		eid := strings.TrimSuffix(strings.TrimPrefix(p, "/exec/"), "/json")
		rec, ok := f.execs[eid]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Running": f.execAlwaysRunning, "ExitCode": rec.exitCode})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestEgressProxyWiringAndCarryForwards(t *testing.T) {
	ctx := context.Background()
	fd, cli := startFakeRuntimeDocker(t)

	if _, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "alpha"}); err != nil {
		t.Fatalf("EnsureClientResources: %v", err)
	}
	fd.execHandler = func(_ string, cmd []string) (string, string, int) {
		switch cmd[2] {
		case "health":
			return `{"ok":true,"clients":0,"dns_lookups":0}`, "", 0
		case "set-client":
			host, _, _ := net.SplitHostPort(cmd[5])
			return fmt.Sprintf(`{"client_id":%q,"listen_addr":"%s:31280","allowlist":["api.anthropic.com:443"]}`, cmd[3], host), "", 0
		case "events":
			return `[{"client_id":"alpha","target":"evil.test:443","reason":"not_allowlisted"}]`, "", 0
		case "remove-client":
			return `{"removed":true}`, "", 0
		default:
			return "", "unknown cmd", 1
		}
	}

	id1, err := cli.EnsureEgressProxy(ctx, EgressProxySpec{Image: "acf-egress:test"})
	if err != nil {
		t.Fatalf("EnsureEgressProxy: %v", err)
	}
	fc := fd.containers[id1]
	// T-06 carry-forward: explicit mode=0700 on /run/egress tmpfs + full hardening.
	tmpOpts := fc.obj.HostConfig.Tmpfs[egressProxyTmpfsPath]
	if !strings.Contains(tmpOpts, "mode=0700") || !strings.Contains(tmpOpts, "uid=65532") || !strings.Contains(tmpOpts, "gid=65532") {
		t.Fatalf("/run/egress tmpfs missing mode=0700/uid/gid: %q", tmpOpts)
	}
	if !fc.obj.HostConfig.ReadonlyRootfs || fc.obj.HostConfig.Privileged || !slices.Contains(fc.obj.HostConfig.CapDrop, "ALL") || !hasNoNewPrivileges(fc.obj.HostConfig.SecurityOpt) {
		t.Fatalf("egress proxy missing hardening flags: %+v", fc.obj.HostConfig)
	}

	// Idempotent second call returns same container ID.
	id2, err := cli.EnsureEgressProxy(ctx, EgressProxySpec{Image: "acf-egress:test"})
	if err != nil || id2 != id1 {
		t.Fatalf("second EnsureEgressProxy = (%q, %v), want %q", id2, err, id1)
	}

	// Configure client: must pass explicit non-wildcard <proxyIP>:0 listen_addr (T-06 carry-forward).
	ep, err := cli.ConfigureEgressClient(ctx, "", "alpha", "acf-net-alpha", []string{"api.anthropic.com:443"})
	if err != nil {
		t.Fatalf("ConfigureEgressClient: %v", err)
	}
	if ep.ClientID != "alpha" || !strings.HasSuffix(ep.ListenAddr, ":31280") {
		t.Fatalf("unexpected endpoint: %+v", ep)
	}
	lastSet := fd.execCalls[len(fd.execCalls)-1]
	if len(lastSet) != 6 || lastSet[2] != "set-client" || lastSet[3] != "alpha" || !strings.HasSuffix(lastSet[5], ":0") || strings.HasPrefix(lastSet[5], "0.0.0.0:") {
		t.Fatalf("set-client exec args did not pass explicit non-wildcard listen_addr: %v", lastSet)
	}

	evs, err := cli.EgressBlockedEvents(ctx, "", "alpha")
	if err != nil || len(evs) != 1 || evs[0].Target != "evil.test:443" {
		t.Fatalf("EgressBlockedEvents = (%+v, %v)", evs, err)
	}
	if err := cli.RemoveEgressClient(ctx, "", "alpha", ""); err != nil {
		t.Fatalf("RemoveEgressClient: %v", err)
	}
	if err := cli.StopEgressProxy(ctx, ""); err != nil {
		t.Fatalf("StopEgressProxy: %v", err)
	}
	if len(fd.containers) != 0 {
		t.Fatalf("proxy container still present after StopEgressProxy")
	}

	// Drift refusal: unmanaged container with proxy name must fail closed and never be stopped.
	fd.containers["unm-1"] = &fakeContainer{obj: containerInspectObj{ID: "unm-1", Name: "/" + EgressProxyContainerName}}
	if _, err := cli.EnsureEgressProxy(ctx, EgressProxySpec{Image: "acf-egress:test"}); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("EnsureEgressProxy on unmanaged = %v; want ErrResourceDrift", err)
	}
	if err := cli.StopEgressProxy(ctx, ""); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("StopEgressProxy on unmanaged = %v; want ErrResourceDrift", err)
	}
	delete(fd.containers, "unm-1")
}

func TestEgressProxyFailClosedPaths(t *testing.T) {
	ctx := context.Background()
	fd, cli := startFakeRuntimeDocker(t)

	if _, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "alpha"}); err != nil {
		t.Fatalf("EnsureClientResources: %v", err)
	}
	fd.execHandler = func(_ string, cmd []string) (string, string, int) {
		switch cmd[2] {
		case "health":
			return `{"ok":true}`, "", 0
		case "set-client":
			host, _, _ := net.SplitHostPort(cmd[5])
			return fmt.Sprintf(`{"client_id":%q,"listen_addr":"%s:31280","allowlist":["api.anthropic.com:443"]}`, cmd[3], host), "", 0
		default:
			return "", "", 0
		}
	}
	id, err := cli.EnsureEgressProxy(ctx, EgressProxySpec{Image: "acf-egress:test"})
	if err != nil {
		t.Fatalf("EnsureEgressProxy: %v", err)
	}

	// Wrong image on existing proxy -> ErrResourceDrift.
	if _, err := cli.EnsureEgressProxy(ctx, EgressProxySpec{Image: "acf-egress:other"}); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("wrong image err = %v; want ErrResourceDrift", err)
	}

	// Drifted hardening (host network, missing memory cap, missing tmpfs noexec) -> ErrResourceDrift.
	orig := fd.containers[id].obj
	for name, mutate := range map[string]func(*containerInspectObj){
		"host-network": func(o *containerInspectObj) { o.HostConfig.NetworkMode = "host" },
		"zero-memory":  func(o *containerInspectObj) { o.HostConfig.Memory = 0 },
		"missing-noexec": func(o *containerInspectObj) {
			o.HostConfig.Tmpfs[egressProxyTmpfsPath] = "rw,mode=0700,uid=65532,gid=65532"
		},
	} {
		o := orig
		o.HostConfig.Tmpfs = map[string]string{egressProxyTmpfsPath: egressProxyTmpfsOpts}
		mutate(&o)
		fd.containers[id].obj = o
		if _, err := cli.EnsureEgressProxy(ctx, EgressProxySpec{Image: "acf-egress:test"}); !errors.Is(err, ErrResourceDrift) {
			t.Fatalf("%s: got %v; want ErrResourceDrift", name, err)
		}
	}
	fd.containers[id].obj = orig

	// RemoveEgressClient refuses wrong network name.
	if err := cli.RemoveEgressClient(ctx, "", "alpha", "bridge"); !errors.Is(err, ErrInvalidResourceSpec) {
		t.Fatalf("RemoveEgressClient(bridge) = %v; want ErrInvalidResourceSpec", err)
	}

	// ConfigureEgressClient fails closed when network connect assigns no IP.
	fd.skipConnectIP = true
	if _, err := cli.ConfigureEgressClient(ctx, "", "alpha", "acf-net-alpha", []string{"api.anthropic.com:443"}); !errors.Is(err, ErrEgressProxyUnhealthy) {
		t.Fatalf("ConfigureEgressClient(no IP) = %v; want ErrEgressProxyUnhealthy", err)
	}
	fd.skipConnectIP = false

	// ConfigureEgressClient fails closed on non-zero exec exit code.
	fd.execHandler = func(_ string, cmd []string) (string, string, int) {
		if cmd[2] == "set-client" {
			return "", "bad allowlist", 2
		}
		return `{"ok":true}`, "", 0
	}
	if _, err := cli.ConfigureEgressClient(ctx, "", "alpha", "acf-net-alpha", []string{"api.anthropic.com:443"}); !errors.Is(err, ErrEgressProxyUnhealthy) {
		t.Fatalf("ConfigureEgressClient(exit 2) = %v; want ErrEgressProxyUnhealthy", err)
	}

	// ConfigureEgressClient fails closed when returned listen_addr host != proxyIP.
	fd.execHandler = func(_ string, cmd []string) (string, string, int) {
		if cmd[2] == "set-client" {
			return `{"client_id":"alpha","listen_addr":"127.0.0.1:31280","allowlist":["api.anthropic.com:443"]}`, "", 0
		}
		return `{"ok":true}`, "", 0
	}
	if _, err := cli.ConfigureEgressClient(ctx, "", "alpha", "acf-net-alpha", []string{"api.anthropic.com:443"}); !errors.Is(err, ErrEgressProxyUnhealthy) {
		t.Fatalf("ConfigureEgressClient(mismatched host IP) = %v; want ErrEgressProxyUnhealthy", err)
	}

	// ExecContainer fails closed when Running stays true.
	fd.execAlwaysRunning = true
	if _, err := cli.ExecContainer(ctx, id, []string{"/factory-egress", "ctl", "health"}); err == nil {
		t.Fatal("expected ExecContainer error when Running stays true")
	}
}

func realTempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(tempRoot(t))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	return d
}

func TestStartStopSessionContainerHardeningAndValidation(t *testing.T) {
	ctx := context.Background()
	fd, cli := startFakeRuntimeDocker(t)

	res, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "northwind", Overlays: []string{"nm"}})
	if err != nil {
		t.Fatalf("EnsureClientResources: %v", err)
	}
	clientRoot := realTempDir(t)

	spec := SessionContainerSpec{
		SessionID:    "sess-1",
		ClientID:     "northwind",
		Harness:      "claude",
		TicketID:     "T-07a",
		Image:        "acf-session:local",
		ClientRoot:   clientRoot,
		WorkDir:      "/work/app",
		ReadOnlyWork: true,
		NetworkName:  res.NetworkName,
		LoginVolume:  res.LoginVolumes["claude"],
		CacheVolume:  res.CacheVolume,
		Overlays:     map[string]string{"app/node_modules": res.Overlays["nm"]},
		Limits:       SessionLimits{MemoryMB: 2048, CPUs: 2.0, PIDs: 512},
		Env: map[string]string{
			"ACF_EGRESS_PROXY": "http://172.28.0.11:31280",
			"HTTP_PROXY":       "http://172.28.0.11:31280",
			"HTTPS_PROXY":      "http://172.28.0.11:31280",
			"NO_PROXY":         "127.0.0.1,localhost",
			"HOME":             "/root", // must be overridden back to SessionHome
		},
		Cmd: []string{"sleep", "60"},
	}

	info, err := cli.StartSessionContainer(ctx, spec)
	if err != nil {
		t.Fatalf("StartSessionContainer: %v", err)
	}
	if !info.Running || info.ClientID != "northwind" || info.SessionID != "sess-1" || info.Harness != "claude" {
		t.Fatalf("unexpected SessionContainerInfo: %+v", info)
	}

	fc := fd.containers[info.ID]
	var payload struct {
		User       string            `json:"User"`
		WorkingDir string            `json:"WorkingDir"`
		Env        []string          `json:"Env"`
		Labels     map[string]string `json:"Labels"`
		HostConfig struct {
			Privileged     bool              `json:"Privileged"`
			ReadonlyRootfs bool              `json:"ReadonlyRootfs"`
			CapDrop        []string          `json:"CapDrop"`
			SecurityOpt    []string          `json:"SecurityOpt"`
			Tmpfs          map[string]string `json:"Tmpfs"`
			Memory         int64             `json:"Memory"`
			MemorySwap     int64             `json:"MemorySwap"`
			NanoCpus       int64             `json:"NanoCpus"`
			PidsLimit      int64             `json:"PidsLimit"`
			NetworkMode    string            `json:"NetworkMode"`
			Mounts         []mountSpec       `json:"Mounts"`
		} `json:"HostConfig"`
	}
	if err := json.Unmarshal([]byte(fc.createRaw), &payload); err != nil {
		t.Fatalf("decode create payload: %v", err)
	}
	if payload.User != "1000:1000" || payload.WorkingDir != "/work/app" ||
		payload.HostConfig.Privileged || !payload.HostConfig.ReadonlyRootfs ||
		!slices.Contains(payload.HostConfig.CapDrop, "ALL") || !slices.Contains(payload.HostConfig.SecurityOpt, "no-new-privileges:true") ||
		payload.HostConfig.Tmpfs["/tmp"] != sessionTmpfsOpts ||
		payload.HostConfig.Memory != 2048*1024*1024 || payload.HostConfig.MemorySwap != payload.HostConfig.Memory ||
		payload.HostConfig.NanoCpus != 2_000_000_000 || payload.HostConfig.PidsLimit != 512 ||
		payload.HostConfig.NetworkMode != "acf-net-northwind" {
		t.Fatalf("session container missing hardening invariants: %+v", payload)
	}
	if !slices.Contains(payload.Env, "HOME=/home/agent") || !slices.Contains(payload.Env, "CLAUDE_CONFIG_DIR=/home/agent/.claude") || !slices.Contains(payload.Env, "DISABLE_UPDATES=1") {
		t.Fatalf("session env missing enforced invariants: %v", payload.Env)
	}
	if len(payload.HostConfig.Mounts) != 4 {
		t.Fatalf("expected 4 mounts (work, claude login, cache, overlay), got %+v", payload.HostConfig.Mounts)
	}
	if payload.HostConfig.Mounts[0] != (mountSpec{Type: "bind", Source: clientRoot, Target: "/work", ReadOnly: true}) ||
		payload.HostConfig.Mounts[1] != (mountSpec{Type: "volume", Source: "login-northwind-claude", Target: "/home/agent/.claude", ReadOnly: false}) ||
		payload.HostConfig.Mounts[2] != (mountSpec{Type: "volume", Source: "acf-cache-northwind", Target: "/home/agent/.cache", ReadOnly: false}) ||
		payload.HostConfig.Mounts[3] != (mountSpec{Type: "volume", Source: "acf-overlay-northwind-nm", Target: "/work/app/node_modules", ReadOnly: true}) {
		t.Fatalf("unexpected mounts: %+v", payload.HostConfig.Mounts)
	}

	// Memory snapshot accounts for running session container's 2 GB cap.
	snap, err := cli.EngineMemorySnapshot(ctx)
	if err != nil {
		t.Fatalf("EngineMemorySnapshot: %v", err)
	}
	if snap.TotalBytes != fd.memTotal || snap.ReservedBytes != 2048*1024*1024 || snap.AvailableBytes != fd.memTotal-2048*1024*1024 {
		t.Fatalf("unexpected MemorySnapshot: %+v", snap)
	}

	// Stop removes container with v=false (preserving named volumes).
	if err := cli.StopSessionContainer(ctx, info.ID); err != nil {
		t.Fatalf("StopSessionContainer: %v", err)
	}
	if !strings.Contains(fd.lastDeleteQuery, "v=false") || len(fd.containers) != 0 {
		t.Fatalf("stop did not remove cleanly with v=false: query=%q remaining=%d", fd.lastDeleteQuery, len(fd.containers))
	}
	// Idempotent stop on already-removed container.
	if err := cli.StopSessionContainer(ctx, info.ID); err != nil {
		t.Fatalf("second StopSessionContainer should ignore 404: %v", err)
	}

	// Writable session with overlays runs one-shot hardened non-root volume-init and cleans it up.
	fd.createdPayloads = nil
	specRW := spec
	specRW.SessionID = "sess-2"
	specRW.ReadOnlyWork = false
	infoRW, err := cli.StartSessionContainer(ctx, specRW)
	if err != nil {
		t.Fatalf("StartSessionContainer(RW+overlay): %v", err)
	}
	var foundInit bool
	for _, raw := range fd.createdPayloads {
		var initPayload struct {
			User       string            `json:"User"`
			Entrypoint []string          `json:"Entrypoint"`
			Cmd        []string          `json:"Cmd"`
			Labels     map[string]string `json:"Labels"`
			HostConfig struct {
				CapDrop        []string    `json:"CapDrop"`
				CapAdd         []string    `json:"CapAdd"`
				ReadonlyRootfs bool        `json:"ReadonlyRootfs"`
				NetworkMode    string      `json:"NetworkMode"`
				Mounts         []mountSpec `json:"Mounts"`
			} `json:"HostConfig"`
		}
		if json.Unmarshal([]byte(raw), &initPayload) == nil && initPayload.Labels[LabelKind] == "volume-init" {
			foundInit = true
			if initPayload.User != "1000:1000" ||
				!slices.Equal(initPayload.Entrypoint, []string{"/usr/local/factory/bin/factory-forwarder", "--version"}) ||
				len(initPayload.Cmd) != 0 ||
				len(initPayload.HostConfig.CapAdd) != 0 ||
				!slices.Contains(initPayload.HostConfig.CapDrop, "ALL") ||
				!initPayload.HostConfig.ReadonlyRootfs ||
				initPayload.HostConfig.NetworkMode != "none" ||
				len(initPayload.HostConfig.Mounts) != 1 ||
				initPayload.HostConfig.Mounts[0] != (mountSpec{Type: "volume", Source: res.Overlays["nm"], Target: "/home/agent/.cache", ReadOnly: false}) {
				t.Fatalf("volume-init container not properly hardened: %+v", initPayload)
			}
		}
	}
	if !foundInit {
		t.Fatal("expected volume-init container creation for RW session with overlay")
	}
	if err := cli.StopSessionContainer(ctx, infoRW.ID); err != nil {
		t.Fatalf("StopSessionContainer(RW): %v", err)
	}
	if len(fd.containers) != 0 {
		t.Fatalf("RW overlay session or volume-init leaked %d container(s)", len(fd.containers))
	}

	// agy harness mounts $HOME/.gemini and never $HOME/.claude.
	specAgy := spec
	specAgy.SessionID = "sess-agy"
	specAgy.Harness = "agy"
	specAgy.LoginVolume = res.LoginVolumes["agy"]
	specAgy.Overlays = nil
	infoAgy, err := cli.StartSessionContainer(ctx, specAgy)
	if err != nil {
		t.Fatalf("StartSessionContainer(agy): %v", err)
	}
	var agyPayload struct {
		HostConfig struct {
			Mounts []mountSpec `json:"Mounts"`
		} `json:"HostConfig"`
	}
	if err := json.Unmarshal([]byte(fd.containers[infoAgy.ID].createRaw), &agyPayload); err != nil {
		t.Fatal(err)
	}
	var hasGemini, hasClaude bool
	for _, m := range agyPayload.HostConfig.Mounts {
		if m.Target == "/home/agent/.gemini" && m.Source == res.LoginVolumes["agy"] {
			hasGemini = true
		}
		if m.Target == "/home/agent/.claude" {
			hasClaude = true
		}
	}
	if !hasGemini || hasClaude {
		t.Fatalf("agy session mounts wrong (hasGemini=%t hasClaude=%t): %+v", hasGemini, hasClaude, agyPayload.HostConfig.Mounts)
	}
	if err := cli.StopSessionContainer(ctx, infoAgy.ID); err != nil {
		t.Fatalf("StopSessionContainer(agy): %v", err)
	}

	// Rollback on start failure leaves zero orphaned containers.
	fd.failStart = true
	if _, err := cli.StartSessionContainer(ctx, spec); err == nil {
		t.Fatal("expected start failure")
	}
	if len(fd.containers) != 0 {
		t.Fatalf("failed start leaked %d container(s)", len(fd.containers))
	}
	fd.failStart = false

	// Unmanaged container refused on stop and exec.
	fd.containers["foreign"] = &fakeContainer{obj: containerInspectObj{ID: "foreign", Name: "/foreign"}}
	if err := cli.StopSessionContainer(ctx, "foreign"); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("StopSessionContainer(foreign) = %v; want ErrResourceDrift", err)
	}
	if _, err := cli.ExecContainer(ctx, "foreign", []string{"true"}); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("ExecContainer(foreign) = %v; want ErrResourceDrift", err)
	}
}

func TestSessionSpecFailClosedValidation(t *testing.T) {
	ctx := context.Background()
	fd, cli := startFakeRuntimeDocker(t)
	if _, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "alpha"}); err != nil {
		t.Fatal(err)
	}
	root := realTempDir(t)
	symRoot := filepath.Join(realTempDir(t), "sym")
	if err := os.Symlink(root, symRoot); err != nil {
		t.Fatal(err)
	}
	sshRoot := realTempDir(t)
	if err := os.Mkdir(filepath.Join(sshRoot, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}

	base := SessionContainerSpec{
		SessionID:   "s1",
		ClientID:    "alpha",
		Harness:     "agy",
		Image:       "acf-session:local",
		ClientRoot:  root,
		NetworkName: "acf-net-alpha",
		LoginVolume: "login-alpha-agy",
		CacheVolume: "acf-cache-alpha",
		Limits:      SessionLimits{MemoryMB: 512, CPUs: 1, PIDs: 128},
	}

	badSpecs := []func(*SessionContainerSpec){
		func(s *SessionContainerSpec) { s.SessionID = "../bad" },
		func(s *SessionContainerSpec) { s.ClientID = "UPPER" },
		func(s *SessionContainerSpec) { s.Harness = "codex" },
		func(s *SessionContainerSpec) { s.Image = "" },
		func(s *SessionContainerSpec) { s.ClientRoot = "/" },
		func(s *SessionContainerSpec) { s.ClientRoot = symRoot },
		func(s *SessionContainerSpec) { s.ClientRoot = sshRoot },
		func(s *SessionContainerSpec) { s.WorkDir = "/etc" },
		func(s *SessionContainerSpec) { s.WorkDir = "/work/../etc" },
		func(s *SessionContainerSpec) { s.SessionHome = "/root" },
		func(s *SessionContainerSpec) { s.User = "0:0" },
		func(s *SessionContainerSpec) { s.User = "root:root" },
		func(s *SessionContainerSpec) { s.NetworkName = "host" },
		func(s *SessionContainerSpec) { s.NetworkName = "acf-net-beta" },
		func(s *SessionContainerSpec) { s.CacheVolume = "acf-cache-beta" },
		func(s *SessionContainerSpec) { s.Overlays = map[string]string{"../escape": "acf-overlay-alpha-x"} },
		func(s *SessionContainerSpec) {
			s.Overlays = map[string]string{"app/nm": "acf-overlay-alpha-x", "./app/nm": "acf-overlay-alpha-y"}
		},
		func(s *SessionContainerSpec) { s.Limits.MemoryMB = 0 },
		func(s *SessionContainerSpec) { s.Limits.MemoryMB = 5 },
		func(s *SessionContainerSpec) { s.Limits.MemoryMB = 1<<20 + 1 },
		func(s *SessionContainerSpec) { s.Limits.CPUs = 0 },
		func(s *SessionContainerSpec) { s.Limits.CPUs = 1e-12 },
		func(s *SessionContainerSpec) { s.Limits.CPUs = 2000 },
		func(s *SessionContainerSpec) { s.Limits.PIDs = -1 },
		func(s *SessionContainerSpec) { s.Env = map[string]string{"BAD KEY": "x"} },
		func(s *SessionContainerSpec) { s.Env = map[string]string{"OK": "line1\nline2"} },
	}
	for i, mutate := range badSpecs {
		s := base
		mutate(&s)
		if _, err := cli.StartSessionContainer(ctx, s); !errors.Is(err, ErrInvalidResourceSpec) {
			t.Errorf("case %d: got err=%v; want ErrInvalidResourceSpec", i, err)
		}
	}

	// Drift check: wrong-harness login volume (claude volume for agy session) fails closed with ErrResourceDrift.
	sWrongHarness := base
	sWrongHarness.LoginVolume = "login-alpha-claude"
	if _, err := cli.StartSessionContainer(ctx, sWrongHarness); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("wrong harness login volume err = %v; want ErrResourceDrift", err)
	}
	// Drift check: non-internal network fails closed.
	n := fd.nets["acf-net-alpha"]
	n.Internal = false
	fd.nets["acf-net-alpha"] = n
	if _, err := cli.StartSessionContainer(ctx, base); !errors.Is(err, ErrResourceDrift) {
		t.Fatalf("non-internal network err = %v; want ErrResourceDrift", err)
	}
}

func TestDemuxDockerStreamErrors(t *testing.T) {
	if _, _, err := demuxDockerStream([]byte{1, 0, 0}); err == nil {
		t.Fatal("expected error for truncated header")
	}
	if _, _, err := demuxDockerStream([]byte{9, 0, 0, 0, 0, 0, 0, 1, 'a'}); err == nil {
		t.Fatal("expected error for invalid stream type")
	}
	if _, _, err := demuxDockerStream([]byte{1, 0, 0, 0, 0, 0, 0, 5, 'a', 'b'}); err == nil {
		t.Fatal("expected error for truncated payload")
	}
	raw := append(encodeDockerFrame(1, []byte("out")), encodeDockerFrame(2, []byte("err"))...)
	out, errOut, err := demuxDockerStream(raw)
	if err != nil || string(out) != "out" || string(errOut) != "err" {
		t.Fatalf("demux = (%q, %q, %v)", out, errOut, err)
	}
}

func matchContainerLabels(labels map[string]string, wants []string) bool {
	if len(wants) == 0 {
		return labels[LabelManaged] == "true"
	}
	for _, w := range wants {
		k, v, ok := strings.Cut(w, "=")
		if !ok || labels[k] != v {
			return false
		}
	}
	return true
}

func newFakeInspectContainer(id, name string, running bool, status string, exitCode int, labels map[string]string) *fakeContainer {
	var obj containerInspectObj
	obj.ID = id
	obj.Name = name
	obj.Config.Labels = labels
	obj.State.Running = running
	obj.State.Status = status
	obj.State.ExitCode = exitCode
	return &fakeContainer{obj: obj}
}

func TestListSessionContainers(t *testing.T) {
	ctx := context.Background()
	fd, cli := startFakeRuntimeDocker(t)

	fd.mu.Lock()
	fd.containers["cid-running"] = newFakeInspectContainer("cid-running", "/acf-sess-1", true, "running", 0, map[string]string{
		LabelManaged: "true",
		LabelKind:    KindSession,
		LabelClient:  "alpha",
		LabelSession: "sess-1",
		LabelHarness: "claude",
	})
	fd.containers["cid-stopped"] = newFakeInspectContainer("cid-stopped", "/acf-sess-2", false, "exited", 137, map[string]string{
		LabelManaged: "true",
		LabelKind:    KindSession,
		LabelClient:  "alpha",
		LabelSession: "sess-2",
		LabelHarness: "agy",
	})
	fd.containers["cid-proxy"] = newFakeInspectContainer("cid-proxy", "/acf-proxy-alpha", true, "running", 0, map[string]string{
		LabelManaged: "true",
		LabelKind:    "egress-proxy",
		LabelClient:  "alpha",
	})
	fd.containers["cid-unmanaged"] = newFakeInspectContainer("cid-unmanaged", "/other-container", true, "running", 0, map[string]string{
		LabelKind: KindSession,
	})
	// Simulate a container disappearing (404) between /containers/json and /containers/<id>/json.
	fd.extraListIDs = []string{"cid-vanished-404"}
	fd.mu.Unlock()

	got, err := cli.ListSessionContainers(ctx)
	if err != nil {
		t.Fatalf("ListSessionContainers() error = %v", err)
	}
	if !strings.Contains(fd.lastListQuery, "all=true") ||
		!strings.Contains(fd.lastListQuery, LabelManaged+"%3Dtrue") ||
		!strings.Contains(fd.lastListQuery, LabelKind+"%3D"+KindSession) {
		t.Fatalf("unexpected list query: %q", fd.lastListQuery)
	}
	var ids []string
	for _, info := range got {
		ids = append(ids, info.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"cid-running", "cid-stopped"}) {
		t.Fatalf("listed container IDs = %v, want [cid-running cid-stopped]", ids)
	}

	// Fail closed on /containers/json error.
	fd.mu.Lock()
	fd.failListStatus = http.StatusInternalServerError
	fd.mu.Unlock()
	if res, err := cli.ListSessionContainers(ctx); err == nil || res != nil {
		t.Fatalf("expected error and nil slice on list HTTP 500, got (%v, %v)", res, err)
	}

	// Fail closed on per-container inspect HTTP error mid-loop (must not return partial slice).
	fd.mu.Lock()
	fd.failListStatus = 0
	fd.extraListIDs = nil
	fd.failInspectID = "cid-stopped"
	fd.failInspectStatus = http.StatusInternalServerError
	fd.mu.Unlock()
	if res, err := cli.ListSessionContainers(ctx); err == nil || res != nil {
		t.Fatalf("expected error and nil slice on inspect HTTP 500, got (%v, %v)", res, err)
	}

	// Fail closed on context cancellation / transport error mid-loop.
	cancelCtx, cancel := context.WithCancel(ctx)
	fd.mu.Lock()
	fd.failInspectID = ""
	fd.failInspectStatus = 0
	fd.inspectHook = func(string) { cancel() }
	fd.mu.Unlock()
	if res, err := cli.ListSessionContainers(cancelCtx); !errors.Is(err, context.Canceled) || res != nil {
		t.Fatalf("expected context.Canceled and nil slice on mid-loop cancel, got (%v, %v)", res, err)
	}
}
