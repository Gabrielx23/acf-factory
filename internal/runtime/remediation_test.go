package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBuildImageAPIAndImageExists(t *testing.T) {
	ctxDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(ctxDir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctxDir, ".dockerignore"), []byte("ignored.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctxDir, "ignored.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	var gotTag, gotPlatform, gotDF string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/images/test%3Alatest/json", r.Method == http.MethodGet && r.URL.Path == "/images/test:latest/json":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"Id":"sha256:abc"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/images/"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/build":
			gotTag = r.URL.Query().Get("t")
			gotPlatform = r.URL.Query().Get("platform")
			gotDF = r.URL.Query().Get("dockerfile")
			b, _ := io.ReadAll(r.Body)
			tr := tar.NewReader(bytes.NewReader(b))
			foundDF, foundIgnored := false, false
			for {
				hdr, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"message":"bad tar"}`))
					return
				}
				if hdr.Name == "Dockerfile" {
					foundDF = true
				}
				if hdr.Name == "ignored.txt" {
					foundIgnored = true
				}
			}
			if !foundDF || foundIgnored {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"message":"bad tar"}`))
				return
			}
			_, _ = w.Write([]byte(`{"stream":"Step 1/1 : FROM scratch\n"}` + "\n"))
		}
	}))
	defer srv.Close()

	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	hc := &http.Client{Transport: tr}

	if ok, err := ImageExistsAPI(context.Background(), hc, "test:latest"); err != nil || !ok {
		t.Fatalf("ImageExistsAPI(existing) = (%v, %v)", ok, err)
	}
	if ok, err := ImageExistsAPI(context.Background(), hc, "missing:latest"); err != nil || ok {
		t.Fatalf("ImageExistsAPI(missing) = (%v, %v)", ok, err)
	}

	logOut, err := BuildImageAPI(context.Background(), hc, ctxDir, "Dockerfile", "test:local", "linux/arm64", map[string]string{"FOO": "bar"})
	if err != nil {
		t.Fatalf("BuildImageAPI: %v (log=%s)", err, logOut)
	}
	if gotTag != "test:local" || gotPlatform != "linux/arm64" || gotDF != "Dockerfile" {
		t.Fatalf("unexpected build query: tag=%q platform=%q df=%q", gotTag, gotPlatform, gotDF)
	}
	if !strings.Contains(logOut, "FROM scratch") {
		t.Fatalf("unexpected build log: %q", logOut)
	}
}

func TestAttachResizeAndBrokerMount(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "acf-rt-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if realDir, rErr := filepath.EvalSymlinks(dir); rErr == nil {
		dir = realDir
	}
	sock := filepath.Join(dir, "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var gotResizePath string
	var gotExecUser string
	var gotExtraHosts []string
	var gotSetClientCmd []string
	mux := http.NewServeMux()
	mux.HandleFunc("/containers/sess-1/json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id":     "sess-1",
			"Name":   "/acf-session-acme-s1",
			"State":  map[string]any{"Running": true, "Status": "running"},
			"Config": map[string]any{"User": "1000:1000", "Image": "img:1", "Labels": map[string]string{LabelManaged: "true", LabelKind: KindSession, LabelClient: "acme", LabelSession: "s1", LabelHarness: "claude"}},
			"HostConfig": map[string]any{
				"NetworkMode": "acf-net-acme",
			},
			"NetworkSettings": map[string]any{"Networks": map[string]any{"acf-net-acme": map[string]string{"IPAddress": "10.0.0.2"}}},
		})
	})
	mux.HandleFunc("/containers/sess-1/resize", func(w http.ResponseWriter, r *http.Request) {
		gotResizePath = r.URL.RequestURI()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/containers/sess-1/attach", func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\nhello-tty")
		_ = rw.Flush()
		buf := make([]byte, 4)
		if n, _ := rw.Read(buf); n > 0 {
			_, _ = rw.Write(buf[:n])
			_ = rw.Flush()
		}
	})
	mux.HandleFunc("/containers/create", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			HostConfig struct {
				ExtraHosts []string `json:"ExtraHosts"`
			} `json:"HostConfig"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotExtraHosts = req.HostConfig.ExtraHosts
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"Id":"proxy-1"}`))
	})
	mux.HandleFunc("/containers/proxy-1/json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id":     "proxy-1",
			"State":  map[string]any{"Running": true, "Status": "running"},
			"Config": map[string]any{"User": egressProxyUser, "Image": "proxy:1", "Labels": map[string]string{LabelManaged: "true", LabelKind: KindEgressProxy}},
			"HostConfig": map[string]any{
				"ReadonlyRootfs": true,
				"CapDrop":        []string{"ALL"},
				"SecurityOpt":    []string{"no-new-privileges:true"},
				"Memory":         egressProxyMemoryBytes,
				"PidsLimit":      egressProxyPidsLimit,
				"Tmpfs":          map[string]string{egressProxyTmpfsPath: egressProxyTmpfsOpts},
			},
			"NetworkSettings": map[string]any{"Networks": map[string]any{"acf-net-acme": map[string]string{"IPAddress": "10.0.0.5"}}},
		})
	})
	mux.HandleFunc("/containers/proxy-1/exec", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			User string   `json:"User"`
			Cmd  []string `json:"Cmd"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotExecUser = req.User
		if len(req.Cmd) >= 3 && req.Cmd[2] == "set-client" {
			gotSetClientCmd = req.Cmd
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"Id":"exec-1"}`))
	})
	mux.HandleFunc("/exec/exec-1/start", func(w http.ResponseWriter, _ *http.Request) {
		out := []byte(`{"ok":true,"client_id":"acme","listen_addr":"10.0.0.5:41234"}`)
		hdr := []byte{1, 0, 0, 0, 0, 0, 0, byte(len(out))}
		_, _ = w.Write(append(hdr, out...))
	})
	mux.HandleFunc("/exec/exec-1/json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"Running":false,"ExitCode":0}`))
	})
	mux.HandleFunc("/networks/acf-net-acme", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id": "net-1", "Name": "acf-net-acme", "Driver": "bridge", "Internal": true, "EnableIPv6": false,
			"Labels": map[string]string{LabelManaged: "true", LabelKind: KindClientInternal, LabelClient: "acme"},
		})
	})
	mux.HandleFunc("/containers/proxy-1/start", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	cli, err := NewEngineClient(EngineInfo{Kind: EngineDockerEngine, SocketPath: sock})
	if err != nil {
		t.Fatal(err)
	}

	rw, err := cli.AttachContainerTTY(context.Background(), "sess-1")
	if err != nil {
		t.Fatalf("AttachContainerTTY: %v", err)
	}
	defer rw.Close()
	buf := make([]byte, 9)
	if _, err := io.ReadFull(rw, buf); err != nil || string(buf) != "hello-tty" {
		t.Fatalf("attach read = %q err=%v", buf, err)
	}
	if _, err := rw.Write([]byte("ping")); err != nil {
		t.Fatalf("attach write: %v", err)
	}
	echo := make([]byte, 4)
	if _, err := io.ReadFull(rw, echo); err != nil || string(echo) != "ping" {
		t.Fatalf("attach echo = %q err=%v", echo, err)
	}

	if err := cli.ResizeContainerTTY(context.Background(), "sess-1", 120, 40); err != nil {
		t.Fatalf("ResizeContainerTTY: %v", err)
	}
	if gotResizePath != "/containers/sess-1/resize?h=40&w=120" {
		t.Fatalf("resize URI = %q", gotResizePath)
	}

	// EnsureEgressProxy sends ExtraHosts + ConfigureEgressClientWithHostPorts passes -host-ports and non-root User.
	// Note: inspect returns proxy-1 on GET; test create ExtraHosts by pointing at fresh name.
	mux.HandleFunc("/containers/new-proxy/json", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	_, _ = cli.EnsureEgressProxy(context.Background(), EgressProxySpec{Image: "proxy:1", ContainerName: "new-proxy"})
	if !slices.Contains(gotExtraHosts, "host.docker.internal:host-gateway") {
		t.Fatalf("egress proxy ExtraHosts = %v, want host.docker.internal:host-gateway", gotExtraHosts)
	}

	ep, err := cli.ConfigureEgressClientWithHostPorts(context.Background(), "proxy-1", "acme", "acf-net-acme", []string{"api.anthropic.com:443"}, []int{5432, 6379})
	if err != nil {
		t.Fatalf("ConfigureEgressClientWithHostPorts: %v", err)
	}
	if ep.ListenAddr != "10.0.0.5:41234" || gotExecUser != egressProxyUser {
		t.Fatalf("ep=%+v execUser=%q", ep, gotExecUser)
	}
	if !slices.Contains(gotSetClientCmd, "-host-ports") || !slices.Contains(gotSetClientCmd, "5432,6379") {
		t.Fatalf("set-client cmd missing host-ports: %v", gotSetClientCmd)
	}

	// Broker socket validation: missing token fails closed.
	bSock := filepath.Join(dir, "broker.sock")
	bLn, err := net.Listen("unix", bSock)
	if err != nil {
		t.Fatal(err)
	}
	defer bLn.Close()
	clientRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = normalizeAndValidateSessionSpec(SessionContainerSpec{
		SessionID: "s1", ClientID: "acme", Harness: "claude", Image: "img:1",
		ClientRoot: clientRoot, LoginVolume: "acf-login-acme", BrokerSocketPath: bSock,
		Limits: SessionLimits{MemoryMB: 512, CPUs: 1, PIDs: 64},
	})
	if err == nil {
		t.Fatal("expected error when BrokerSocketPath set without BrokerToken")
	}
	spec, err := normalizeAndValidateSessionSpec(SessionContainerSpec{
		SessionID: "s1", ClientID: "acme", Harness: "claude", Image: "img:1",
		ClientRoot: clientRoot, LoginVolume: "acf-login-acme", BrokerSocketPath: bSock, BrokerToken: "tok123",
		Limits: SessionLimits{MemoryMB: 512, CPUs: 1, PIDs: 64},
	})
	if err != nil || spec.BrokerSocketPath != filepath.Clean(bSock) {
		t.Fatalf("valid broker socket spec failed: %v", err)
	}

	// postCreateCommand parsing.
	sc, err := ParseAndSanitizeDevcontainer([]byte(`{"image":"debian:bookworm","postCreateCommand":"npm ci"}`))
	if err != nil || !slices.Equal(sc.PostCreateCommand, []string{"sh", "-lc", "npm ci"}) {
		t.Fatalf("postCreateCommand parse = %v err=%v", sc.PostCreateCommand, err)
	}
}

func TestStartSessionContainerForwarderEntrypoint(t *testing.T) {
	fd, cli := startFakeRuntimeDocker(t)
	ctx := context.Background()
	res, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "fwd-a"})
	if err != nil {
		t.Fatal(err)
	}
	root := realTempDir(t)
	baseSpec := SessionContainerSpec{
		SessionID: "s-fwd", ClientID: "fwd-a", Harness: "claude", Image: "img:1",
		ClientRoot: root, NetworkName: res.NetworkName,
		LoginVolume: res.LoginVolumes["claude"], CacheVolume: res.CacheVolume,
		Limits: SessionLimits{MemoryMB: 256, CPUs: 1, PIDs: 64},
	}

	// Missing ACF_EGRESS_PROXY with ACF_HOST_PORTS fails closed.
	missingProxy := baseSpec
	missingProxy.Env = map[string]string{"ACF_HOST_PORTS": "5432"}
	if _, err := cli.StartSessionContainer(ctx, missingProxy); !errors.Is(err, ErrInvalidResourceSpec) {
		t.Fatalf("expected ErrInvalidResourceSpec without ACF_EGRESS_PROXY, got %v", err)
	}

	// Missing ACF_EGRESS_PROXY with ACF_PORT_FORWARDS fails closed.
	missingProxyFwd := baseSpec
	missingProxyFwd.Env = map[string]string{"ACF_PORT_FORWARDS": "5432=host.acf.internal:5432"}
	if _, err := cli.StartSessionContainer(ctx, missingProxyFwd); !errors.Is(err, ErrInvalidResourceSpec) {
		t.Fatalf("expected ErrInvalidResourceSpec with ACF_PORT_FORWARDS without proxy, got %v", err)
	}

	// With ACF_EGRESS_PROXY + ACF_HOST_PORTS, Entrypoint is set to factory-entrypoint.
	withFwd := baseSpec
	withFwd.Env = map[string]string{"ACF_HOST_PORTS": "5432", "ACF_EGRESS_PROXY": "10.0.0.5:3128"}
	if _, err := cli.StartSessionContainer(ctx, withFwd); err != nil {
		t.Fatalf("StartSessionContainer with forwarder: %v", err)
	}
	fd.mu.Lock()
	raw := fd.createdPayloads[len(fd.createdPayloads)-1]
	fd.mu.Unlock()
	var payload struct {
		Entrypoint []string `json:"Entrypoint"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(payload.Entrypoint, []string{"/usr/local/factory/bin/factory-entrypoint"}) {
		t.Fatalf("Entrypoint = %v, want [/usr/local/factory/bin/factory-entrypoint]", payload.Entrypoint)
	}
}

func TestStartSessionContainerBrokerTCPPort(t *testing.T) {
	fd, cli := startFakeRuntimeDocker(t)
	ctx := context.Background()
	res, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "tcp-a"})
	if err != nil {
		t.Fatal(err)
	}
	root := realTempDir(t)
	base := SessionContainerSpec{
		SessionID: "s-tcp", ClientID: "tcp-a", Harness: "claude", Image: "img:1",
		ClientRoot: root, NetworkName: res.NetworkName,
		LoginVolume: res.LoginVolumes["claude"], CacheVolume: res.CacheVolume,
		Limits: SessionLimits{MemoryMB: 256, CPUs: 1, PIDs: 64},
	}

	// Out-of-bounds port and missing token fail closed.
	badPort := base
	badPort.BrokerTCPPort, badPort.BrokerToken = 70000, "tok"
	if _, err := cli.StartSessionContainer(ctx, badPort); !errors.Is(err, ErrInvalidResourceSpec) {
		t.Fatalf("expected ErrInvalidResourceSpec for port 70000, got %v", err)
	}
	noTok := base
	noTok.BrokerTCPPort = 54321
	if _, err := cli.StartSessionContainer(ctx, noTok); !errors.Is(err, ErrInvalidResourceSpec) {
		t.Fatalf("expected ErrInvalidResourceSpec without BrokerToken, got %v", err)
	}
	noProxy := base
	noProxy.BrokerTCPPort, noProxy.BrokerToken = 54321, "tok"
	if _, err := cli.StartSessionContainer(ctx, noProxy); !errors.Is(err, ErrInvalidResourceSpec) {
		t.Fatalf("expected ErrInvalidResourceSpec without ACF_EGRESS_PROXY, got %v", err)
	}

	okSpec := base
	okSpec.BrokerTCPPort, okSpec.BrokerToken = 54321, "tok-xyz"
	okSpec.Env = map[string]string{
		"ACF_EGRESS_PROXY":     "http://10.0.0.5:3128",
		"ACF_GIT_BROKER_SOCK":  "/evil.sock",
		"acf_git_broker_token": "evil",
	}
	if _, err := cli.StartSessionContainer(ctx, okSpec); err != nil {
		t.Fatalf("StartSessionContainer BrokerTCPPort: %v", err)
	}
	fd.mu.Lock()
	raw := fd.createdPayloads[len(fd.createdPayloads)-1]
	fd.mu.Unlock()
	if strings.Contains(raw, "/run/acf-git-broker/broker.sock") {
		t.Fatalf("BrokerTCPPort mode must not mount unix socket: %s", raw)
	}
	var payload struct {
		Env        []string `json:"Env"`
		Entrypoint []string `json:"Entrypoint"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"ACF_GIT_BROKER_SOCK=/evil.sock", "acf_git_broker_token=evil"} {
		if slices.Contains(payload.Env, forbidden) {
			t.Fatalf("conflicting broker env leaked into container: %q in %v", forbidden, payload.Env)
		}
	}
	for _, want := range []string{
		"ACF_GIT_BROKER_ADDR=host.acf.internal:54321",
		"ACF_GIT_BROKER_SESSION=s-tcp",
		"ACF_GIT_BROKER_TOKEN=tok-xyz",
	} {
		if !slices.Contains(payload.Env, want) {
			t.Fatalf("missing env %q in %v", want, payload.Env)
		}
	}
	if len(payload.Entrypoint) != 0 {
		t.Fatalf("BrokerTCPPort alone must not force factory-entrypoint: %v", payload.Entrypoint)
	}
}
