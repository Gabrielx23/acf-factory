package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSocketProxyContainerCreateAndHardening(t *testing.T) {
	var upstreamCalls int
	rootDir := t.TempDir()
	allowedRoot := filepath.Join(rootDir, "clients", "acme")
	outsideDir := filepath.Join(rootDir, "outside")
	if err := os.MkdirAll(filepath.Join(allowedRoot, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(allowedRoot, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(allowedRoot, "escape")
	if err := os.Symlink(outsideDir, escapeLink); err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := stripAPIVersion(r.URL.Path)
		if r.Method == http.MethodGet {
			switch p {
			case "/_ping":
				upstreamCalls++
				_, _ = w.Write([]byte("OK"))
				return
			case "/containers/managed-1/json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Id":         "managed-1",
					"Config":     map[string]any{"User": "1000:1000", "Labels": map[string]string{LabelManaged: "true", LabelKind: KindSession}},
					"HostConfig": map[string]any{"ReadonlyRootfs": true},
				})
				return
			case "/containers/egress-ro/json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Id":         "egress-ro",
					"Config":     map[string]any{"User": "1000:1000", "Labels": map[string]string{LabelManaged: "true", LabelKind: KindEgressProxy}},
					"HostConfig": map[string]any{"ReadonlyRootfs": true},
				})
				return
			case "/containers/svc-writable/json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Id":         "svc-writable",
					"Config":     map[string]any{"User": "70:70", "Labels": map[string]string{LabelManaged: "true", LabelKind: KindService}},
					"HostConfig": map[string]any{"ReadonlyRootfs": false},
				})
				return
			case "/containers/compose-writable/json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Id":         "compose-writable",
					"Config":     map[string]any{"User": "1000:1000", "Labels": map[string]string{LabelManaged: "true", LabelKind: KindCompose}},
					"HostConfig": map[string]any{"ReadonlyRootfs": false},
				})
				return
			case "/containers/unmanaged-1/json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Id":     "unmanaged-1",
					"Config": map[string]any{"User": "0:0", "Labels": map[string]string{}},
				})
				return
			case "/exec/ex-managed/json":
				_ = json.NewEncoder(w).Encode(map[string]any{"ContainerID": "managed-1"})
				return
			case "/exec/ex-unmanaged/json":
				_ = json.NewEncoder(w).Encode(map[string]any{"ContainerID": "unmanaged-1"})
				return
			case "/volumes/acf-cache-acme":
				_ = json.NewEncoder(w).Encode(map[string]any{"Name": "acf-cache-acme", "Labels": map[string]string{LabelManaged: "true"}})
				return
			case "/volumes/host-vol":
				_ = json.NewEncoder(w).Encode(map[string]any{"Name": "host-vol", "Labels": map[string]string{}})
				return
			case "/networks/acf-net-acme":
				_ = json.NewEncoder(w).Encode(map[string]any{"Name": "acf-net-acme", "Internal": true, "Labels": map[string]string{LabelManaged: "true"}})
				return
			case "/networks/acf-svc-net-acme-s1":
				_ = json.NewEncoder(w).Encode(map[string]any{"Name": "acf-svc-net-acme-s1", "Internal": true, "Labels": map[string]string{LabelManaged: "true"}})
				return
			case "/networks/acf-svc-net-other-s2":
				_ = json.NewEncoder(w).Encode(map[string]any{"Name": "acf-svc-net-other-s2", "Internal": true, "Labels": map[string]string{LabelManaged: "true"}})
				return
			case "/networks/acf-net-bad":
				_ = json.NewEncoder(w).Encode(map[string]any{"Name": "acf-net-bad", "Internal": false, "Labels": map[string]string{LabelManaged: "true"}})
				return
			case "/images/acf-session:latest/json":
				upstreamCalls++
				_, _ = w.Write([]byte(`{"Id":"img-1"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		upstreamCalls++
		if p == "/containers/create" || p == "/volumes/create" || p == "/networks/create" || strings.HasSuffix(p, "/exec") {
			if body, err := io.ReadAll(r.Body); err != nil || len(body) == 0 {
				t.Fatalf("upstream expected non-empty body for %s, err=%v", p, err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"ctr-123"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewSocketProxy(SocketProxyConfig{UpstreamURL: u, AllowedRoots: []string{allowedRoot}})
	if err != nil {
		t.Fatal(err)
	}

	validBody := func(mutate func(map[string]any)) []byte {
		payload := map[string]any{
			"Image":  "acf-session:latest",
			"User":   "1000:1000",
			"Labels": map[string]any{LabelManaged: "true"},
			"HostConfig": map[string]any{
				"Privileged":     false,
				"ReadonlyRootfs": true,
				"CapDrop":        []string{"ALL"},
				"SecurityOpt":    []string{"no-new-privileges:true"},
				"Binds":          []string{filepath.Join(allowedRoot, "repo") + ":/work:rw", "acf-login-acme:/home/dev/.claude:rw"},
				"Mounts":         []map[string]any{{"Type": "bind", "Source": filepath.Join(allowedRoot, "docs")}, {"Type": "volume", "Source": "acf-cache-acme"}},
				"NetworkMode":    "acf-net-acme",
			},
		}
		if mutate != nil {
			mutate(payload)
		}
		b, _ := json.Marshal(payload)
		return b
	}

	cases := []struct {
		name         string
		method, path string
		body         []byte
		wantStatus   int
		wantUpstream bool
	}{
		{"allowed unversioned", http.MethodPost, "/containers/create?name=s1", validBody(nil), http.StatusCreated, true},
		{"allowed versioned", http.MethodPost, "/v1.45/containers/create", validBody(nil), http.StatusCreated, true},
		{"ping passthrough", http.MethodGet, "/_ping", nil, http.StatusOK, true},
		{"image inspect passthrough", http.MethodGet, "/images/acf-session:latest/json", nil, http.StatusOK, true},
		{"refuse privileged", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { p["HostConfig"].(map[string]any)["Privileged"] = true }), http.StatusForbidden, false},
		{"refuse cap_add", http.MethodPost, "/v1.45/containers/create", validBody(func(p map[string]any) { p["HostConfig"].(map[string]any)["CapAdd"] = []string{"NET_ADMIN"} }), http.StatusForbidden, false},
		{"refuse missing cap_drop ALL", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { p["HostConfig"].(map[string]any)["CapDrop"] = []string{} }), http.StatusForbidden, false},
		{"refuse writable rootfs", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { p["HostConfig"].(map[string]any)["ReadonlyRootfs"] = false }), http.StatusForbidden, false},
		{"refuse root user", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { p["User"] = "0:0" }), http.StatusForbidden, false},
		{"refuse empty user", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { delete(p, "User") }), http.StatusForbidden, false},
		{"refuse 0.0.0.0 port binding", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["PortBindings"] = map[string]any{"5432/tcp": []map[string]string{{"HostIp": "0.0.0.0", "HostPort": "5432"}}}
		}), http.StatusForbidden, false},
		{"allow loopback port binding", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["PortBindings"] = map[string]any{"5432/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": "5432"}}}
		}), http.StatusCreated, true},
		{"refuse masked paths", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["MaskedPaths"] = []string{}
			p["HostConfig"].(map[string]any)["Sysctls"] = map[string]string{"net.ipv4.ip_forward": "1"}
		}), http.StatusForbidden, false},
		{"refuse custom MaskedPaths", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["MaskedPaths"] = []string{"/proc/kcore"}
		}), http.StatusForbidden, false},
		{"refuse missing no-new-privileges", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { p["HostConfig"].(map[string]any)["SecurityOpt"] = []string{} }), http.StatusForbidden, false},
		{"refuse host pid", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { p["HostConfig"].(map[string]any)["PidMode"] = "host" }), http.StatusForbidden, false},
		{"refuse host net", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { p["HostConfig"].(map[string]any)["NetworkMode"] = "host" }), http.StatusForbidden, false},
		{"refuse unlabelled", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { p["Labels"] = map[string]any{} }), http.StatusForbidden, false},
		{"refuse out-of-root bind", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["Binds"] = []string{"/var/run/docker.sock:/var/run/docker.sock"}
		}), http.StatusForbidden, false},
		{"refuse symlink escape bind", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["Binds"] = []string{escapeLink + ":/work:rw"}
		}), http.StatusForbidden, false},
		{"refuse symlink escape mount", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["Mounts"] = []map[string]any{{"Type": "bind", "Source": escapeLink}}
		}), http.StatusForbidden, false},
		{"refuse traversal bind", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["Binds"] = []string{allowedRoot + "/../../etc/passwd:/etc/passwd:ro"}
		}), http.StatusForbidden, false},
		{"refuse prefix collision mount", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["Mounts"] = []map[string]any{{"Type": "bind", "Source": allowedRoot + "-evil/repo"}}
		}), http.StatusForbidden, false},
		{"refuse malformed JSON", http.MethodPost, "/containers/create", []byte(`{"Image":`), http.StatusBadRequest, false},
		{"refuse missing Image", http.MethodPost, "/containers/create", validBody(func(p map[string]any) { delete(p, "Image") }), http.StatusBadRequest, false},
		{"refuse nnp override", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["SecurityOpt"] = []string{"no-new-privileges:true", "no-new-privileges:false"}
		}), http.StatusForbidden, false},
		{"refuse device_requests", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["DeviceRequests"] = []map[string]any{{"Count": -1}}
		}), http.StatusForbidden, false},
		{"refuse volume driver config", http.MethodPost, "/containers/create", validBody(func(p map[string]any) {
			p["HostConfig"].(map[string]any)["Mounts"] = []map[string]any{{
				"Type": "volume", "Source": "v1",
				"VolumeOptions": map[string]any{"DriverConfig": map[string]any{"Name": "local", "Options": map[string]string{"device": "/"}}},
			}}
		}), http.StatusForbidden, false},
		{"allow managed non-root exec", http.MethodPost, "/v1.45/containers/managed-1/exec", []byte(`{"Privileged":false,"User":"1000:1000","Cmd":["sh"]}`), http.StatusCreated, true},
		{"refuse managed exec missing user", http.MethodPost, "/containers/managed-1/exec", []byte(`{"Privileged":false,"Cmd":["sh"]}`), http.StatusForbidden, false},
		{"refuse managed exec root user", http.MethodPost, "/containers/managed-1/exec", []byte(`{"Privileged":false,"User":"root","Cmd":["sh"]}`), http.StatusForbidden, false},
		{"refuse unmanaged container exec", http.MethodPost, "/containers/unmanaged-1/exec", []byte(`{"Privileged":false,"User":"1000:1000","Cmd":["sh"]}`), http.StatusForbidden, false},
		{"refuse privileged exec", http.MethodPost, "/containers/managed-1/exec", []byte(`{"Privileged":true,"User":"1000:1000","Cmd":["sh"]}`), http.StatusForbidden, false},
		{"refuse unmanaged container start", http.MethodPost, "/containers/unmanaged-1/start", nil, http.StatusForbidden, false},
		{"refuse unmanaged container delete", http.MethodDelete, "/containers/unmanaged-1", nil, http.StatusForbidden, false},
		{"allow managed exec start", http.MethodPost, "/exec/ex-managed/start", []byte(`{"Detach":false}`), http.StatusNoContent, true},
		{"refuse unmanaged exec start", http.MethodPost, "/exec/ex-unmanaged/start", []byte(`{"Detach":false}`), http.StatusForbidden, false},
		{"allow managed volume create", http.MethodPost, "/volumes/create", []byte(`{"Name":"acf-cache-acme","Labels":{"acf.factory.managed":"true"}}`), http.StatusCreated, true},
		{"allow versioned managed volume create", http.MethodPost, "/v1.45/volumes/create", []byte(`{"Name":"acf-cache-acme","Labels":{"acf.factory.managed":"true"}}`), http.StatusCreated, true},
		{"refuse unlabelled volume create", http.MethodPost, "/volumes/create", []byte(`{"Name":"evil"}`), http.StatusForbidden, false},
		{"refuse volume create driver_opts", http.MethodPost, "/v1.45/volumes/create", []byte(`{"Name":"evil","Labels":{"acf.factory.managed":"true"},"DriverOpts":{"o":"bind","device":"/"}}`), http.StatusForbidden, false},
		{"refuse unmanaged volume delete", http.MethodDelete, "/volumes/host-vol", nil, http.StatusForbidden, false},
		{"allow managed internal network create", http.MethodPost, "/networks/create", []byte(`{"Name":"acf-net-acme","Driver":"bridge","Internal":true,"EnableIPv6":false,"Labels":{"acf.factory.managed":"true"}}`), http.StatusCreated, true},
		{"refuse non-internal network create", http.MethodPost, "/networks/create", []byte(`{"Name":"acf-net-acme","Driver":"bridge","Internal":false,"Labels":{"acf.factory.managed":"true"}}`), http.StatusForbidden, false},
		{"refuse arbitrary network create", http.MethodPost, "/networks/create", []byte(`{"Name":"evil","Driver":"bridge","Internal":true,"Labels":{"acf.factory.managed":"true"}}`), http.StatusForbidden, false},
		{"refuse network connect unmanaged container", http.MethodPost, "/networks/acf-net-acme/connect", []byte(`{"Container":"unmanaged-1"}`), http.StatusForbidden, false},
		{"allow network connect managed container", http.MethodPost, "/networks/acf-net-acme/connect", []byte(`{"Container":"managed-1"}`), http.StatusNoContent, true},
		{"allow network connect managed session to svc net", http.MethodPost, "/networks/acf-svc-net-acme-s1/connect", []byte(`{"Container":"managed-1"}`), http.StatusNoContent, true},
		{"allow network connect managed egress proxy to client net", http.MethodPost, "/networks/acf-net-acme/connect", []byte(`{"Container":"egress-ro"}`), http.StatusNoContent, true},
		{"refuse network connect writable service to client net", http.MethodPost, "/networks/acf-net-acme/connect", []byte(`{"Container":"svc-writable"}`), http.StatusForbidden, false},
		{"refuse network connect writable service to other svc net", http.MethodPost, "/networks/acf-svc-net-other-s2/connect", []byte(`{"Container":"svc-writable"}`), http.StatusForbidden, false},
		{"refuse network connect writable compose to client net", http.MethodPost, "/networks/acf-net-acme/connect", []byte(`{"Container":"compose-writable"}`), http.StatusForbidden, false},
		{"refuse network connect writable compose to other svc net", http.MethodPost, "/networks/acf-svc-net-other-s2/connect", []byte(`{"Container":"compose-writable"}`), http.StatusForbidden, false},
		{"allow network disconnect writable service", http.MethodPost, "/networks/acf-svc-net-acme-s1/disconnect", []byte(`{"Container":"svc-writable","Force":true}`), http.StatusNoContent, true},
		{"allow network disconnect writable compose", http.MethodPost, "/networks/acf-svc-net-acme-s1/disconnect", []byte(`{"Container":"compose-writable","Force":true}`), http.StatusNoContent, true},
		{"refuse network disconnect unmanaged container", http.MethodPost, "/networks/acf-net-acme/disconnect", []byte(`{"Container":"unmanaged-1","Force":true}`), http.StatusForbidden, false},
		{"refuse bridge network inspect", http.MethodGet, "/networks/bridge", nil, http.StatusForbidden, false},
		{"refuse non-internal managed network", http.MethodGet, "/networks/acf-net-bad", nil, http.StatusForbidden, false},
		{"refuse /build", http.MethodPost, "/build", []byte(`tar`), http.StatusForbidden, false},
		{"refuse /archive", http.MethodPut, "/containers/managed-1/archive", []byte(`tar`), http.StatusForbidden, false},
		{"refuse /commit", http.MethodPost, "/commit", []byte(`{}`), http.StatusForbidden, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := upstreamCalls
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, bytes.NewReader(tc.body)))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if (upstreamCalls > before) != tc.wantUpstream {
				t.Fatalf("upstream called = %v, want %v", upstreamCalls > before, tc.wantUpstream)
			}
		})
	}
}

func TestNewSocketProxyValidation(t *testing.T) {
	for _, cfg := range []SocketProxyConfig{
		{UpstreamSocket: "/var/run/docker.sock", AllowedRoots: []string{"/"}},
		{UpstreamSocket: "/var/run/docker.sock", AllowedRoots: []string{"relative/path"}},
		{UpstreamSocket: "/var/run/docker.sock", AllowedRoots: []string{"/clients/\x00evil"}},
		{UpstreamSocket: "relative.sock", AllowedRoots: []string{"/clients/acme"}},
		{UpstreamSocket: "tcp://127.0.0.1:2375", AllowedRoots: []string{"/clients/acme"}},
	} {
		if _, err := NewSocketProxy(cfg); err == nil {
			t.Errorf("NewSocketProxy(%+v) succeeded; want error", cfg)
		}
	}
	if _, err := NewSocketProxy(SocketProxyConfig{UpstreamSocket: "unix:///var/run/docker.sock", AllowedRoots: []string{"/clients/acme"}}); err != nil {
		t.Fatalf("NewSocketProxy unix:// failed: %v", err)
	}
	for _, badBroker := range []string{"/", "relative/broker", "/tmp/\x00bad"} {
		if _, err := NewSocketProxy(SocketProxyConfig{UpstreamSocket: "/var/run/docker.sock", AllowedRoots: []string{"/clients/acme"}, BrokerSocketDir: badBroker}); err == nil {
			t.Errorf("NewSocketProxy(BrokerSocketDir=%q) succeeded; want error", badBroker)
		}
	}
}

func TestSocketProxyBrokerMountsImagesNetworksAndPull(t *testing.T) {
	base := realTempDir(t)
	allowedRoot := filepath.Join(base, "clients", "acme")
	brokerDir, err := os.MkdirTemp("/tmp", "acf-sb-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(brokerDir) })
	if realBD, rerr := filepath.EvalSymlinks(brokerDir); rerr == nil {
		brokerDir = realBD
	}
	if err := os.MkdirAll(allowedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(brokerDir, "sess-1.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	regFile := filepath.Join(brokerDir, "regular.sock")
	if err := os.WriteFile(regFile, []byte("not-a-socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	symSock := filepath.Join(brokerDir, "link.sock")
	if err := os.Symlink(sockPath, symSock); err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := stripAPIVersion(r.URL.Path)
		switch {
		case r.Method == http.MethodGet && p == "/networks":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/images/") && strings.HasSuffix(p, "/json"):
			_, _ = w.Write([]byte(`{"Id":"img-ns"}`))
		case r.Method == http.MethodGet && p == "/networks/acf-net-missing":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && p == "/networks/bridge":
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": "bridge", "Internal": false, "Labels": map[string]string{}})
		case r.Method == http.MethodPost && p == "/images/create":
			_, _ = w.Write([]byte(`{"status":"Pulled"}` + "\n"))
		case r.Method == http.MethodPost && p == "/containers/create":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"ctr-ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewSocketProxy(SocketProxyConfig{
		UpstreamURL:     u,
		AllowedRoots:    []string{allowedRoot},
		BrokerSocketDir: brokerDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	makeCreate := func(kind, netMode string, ro bool, mounts []map[string]any) []byte {
		b, _ := json.Marshal(map[string]any{
			"Image":  "ghcr.io/org/app:1.0",
			"User":   "1000:1000",
			"Labels": map[string]string{LabelManaged: "true", LabelKind: kind},
			"HostConfig": map[string]any{
				"Privileged":     false,
				"ReadonlyRootfs": ro,
				"CapDrop":        []string{"ALL"},
				"SecurityOpt":    []string{"no-new-privileges:true"},
				"NetworkMode":    netMode,
				"Mounts":         mounts,
			},
		})
		return b
	}

	cases := []struct {
		name         string
		method, path string
		body         []byte
		want         int
	}{
		{"allow broker sock mount", http.MethodPost, "/containers/create", makeCreate(KindSession, "acf-net-acme", true, []map[string]any{{"Type": "bind", "Source": sockPath, "Target": brokerSocketMountTarget}}), http.StatusCreated},
		{"refuse broker regular file", http.MethodPost, "/containers/create", makeCreate(KindSession, "acf-net-acme", true, []map[string]any{{"Type": "bind", "Source": regFile, "Target": brokerSocketMountTarget}}), http.StatusForbidden},
		{"refuse broker symlink", http.MethodPost, "/containers/create", makeCreate(KindSession, "acf-net-acme", true, []map[string]any{{"Type": "bind", "Source": symSock, "Target": brokerSocketMountTarget}}), http.StatusForbidden},
		{"refuse broker wrong target", http.MethodPost, "/containers/create", makeCreate(KindSession, "acf-net-acme", true, []map[string]any{{"Type": "bind", "Source": sockPath, "Target": "/tmp/evil.sock"}}), http.StatusForbidden},
		{"allow service writable root on svc net", http.MethodPost, "/containers/create", makeCreate(KindService, "acf-svc-net-acme-s1", false, nil), http.StatusCreated},
		{"allow compose writable root on svc net", http.MethodPost, "/containers/create", makeCreate(KindCompose, "acf-svc-net-acme-s1", false, nil), http.StatusCreated},
		{"refuse service writable root on client net", http.MethodPost, "/containers/create", makeCreate(KindService, "acf-net-acme", false, nil), http.StatusForbidden},
		{"refuse session writable root", http.MethodPost, "/containers/create", makeCreate(KindSession, "acf-net-acme", false, nil), http.StatusForbidden},
		{"allow namespaced image inspect", http.MethodGet, "/images/ghcr.io%2Forg%2Fapp:1.0/json", nil, http.StatusOK},
		{"allow unescaped namespaced image inspect", http.MethodGet, "/images/library/postgres:16-alpine/json", nil, http.StatusOK},
		{"refuse image inspect dotdot", http.MethodGet, "/images/foo/../bar/json", nil, http.StatusForbidden},
		{"refuse encoded traversal", http.MethodGet, "/images/foo%2f%2e%2e%2fbar/json", nil, http.StatusForbidden},
		{"allow GET /networks", http.MethodGet, "/networks", nil, http.StatusOK},
		{"missing managed network returns 404", http.MethodGet, "/networks/acf-net-missing", nil, http.StatusNotFound},
		{"unmanaged bridge network returns 403", http.MethodGet, "/networks/bridge", nil, http.StatusForbidden},
		{"allow POST /images/create pull", http.MethodPost, "/images/create?fromImage=postgres&tag=16-alpine", nil, http.StatusOK},
		{"refuse image create fromSrc", http.MethodPost, "/images/create?fromSrc=-", nil, http.StatusForbidden},
		{"refuse image create changes", http.MethodPost, "/images/create?fromImage=alpine&changes=CMD+id", nil, http.StatusForbidden},
		{"refuse image create duplicate fromImage", http.MethodPost, "/images/create?fromImage=postgres&fromImage=http://evil", nil, http.StatusForbidden},
		{"refuse image create duplicate tag", http.MethodPost, "/images/create?fromImage=postgres&tag=16&tag=evil", nil, http.StatusForbidden},
		{"refuse image create duplicate platform", http.MethodPost, "/images/create?fromImage=postgres&platform=linux/arm64&platform=linux/amd64", nil, http.StatusForbidden},
		{"refuse image create body", http.MethodPost, "/images/create?fromImage=alpine", []byte("tar"), http.StatusForbidden},
		{"allow service writable root matching endpoint", http.MethodPost, "/containers/create", []byte(`{"Image":"postgres:16-alpine","User":"1000:1000","Labels":{"acf.factory.managed":"true","acf.factory.kind":"service"},"HostConfig":{"Privileged":false,"ReadonlyRootfs":false,"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"],"NetworkMode":"acf-svc-net-acme-s1"},"NetworkingConfig":{"EndpointsConfig":{"acf-svc-net-acme-s1":{"Aliases":["db"]}}}}`), http.StatusCreated},
		{"refuse session endpoint bridge", http.MethodPost, "/containers/create", []byte(`{"Image":"ghcr.io/org/app:1.0","User":"1000:1000","Labels":{"acf.factory.managed":"true","acf.factory.kind":"session"},"HostConfig":{"Privileged":false,"ReadonlyRootfs":true,"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"],"NetworkMode":"acf-net-acme"},"NetworkingConfig":{"EndpointsConfig":{"bridge":{}}}}`), http.StatusForbidden},
		{"refuse session endpoint host", http.MethodPost, "/containers/create", []byte(`{"Image":"ghcr.io/org/app:1.0","User":"1000:1000","Labels":{"acf.factory.managed":"true","acf.factory.kind":"session"},"HostConfig":{"Privileged":false,"ReadonlyRootfs":true,"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"],"NetworkMode":"acf-net-acme"},"NetworkingConfig":{"EndpointsConfig":{"host":{}}}}`), http.StatusForbidden},
		{"refuse service endpoint evil-net", http.MethodPost, "/containers/create", []byte(`{"Image":"postgres:16-alpine","User":"1000:1000","Labels":{"acf.factory.managed":"true","acf.factory.kind":"service"},"HostConfig":{"Privileged":false,"ReadonlyRootfs":false,"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"],"NetworkMode":"acf-svc-net-acme-s1"},"NetworkingConfig":{"EndpointsConfig":{"evil-net":{}}}}`), http.StatusForbidden},
		{"refuse writable service endpoint mismatch client net", http.MethodPost, "/containers/create", []byte(`{"Image":"postgres:16-alpine","User":"1000:1000","Labels":{"acf.factory.managed":"true","acf.factory.kind":"service"},"HostConfig":{"Privileged":false,"ReadonlyRootfs":false,"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"],"NetworkMode":"acf-svc-net-acme-s1"},"NetworkingConfig":{"EndpointsConfig":{"acf-net-acme":{}}}}`), http.StatusForbidden},
		{"refuse writable compose endpoint mismatch svc net", http.MethodPost, "/containers/create", []byte(`{"Image":"redis:7-alpine","User":"1000:1000","Labels":{"acf.factory.managed":"true","acf.factory.kind":"compose"},"HostConfig":{"Privileged":false,"ReadonlyRootfs":false,"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"],"NetworkMode":"acf-svc-net-acme-s1"},"NetworkingConfig":{"EndpointsConfig":{"acf-svc-net-other-s2":{}}}}`), http.StatusForbidden},
		{"refuse endpoint with NetworkID", http.MethodPost, "/containers/create", []byte(`{"Image":"ghcr.io/org/app:1.0","User":"1000:1000","Labels":{"acf.factory.managed":"true","acf.factory.kind":"session"},"HostConfig":{"Privileged":false,"ReadonlyRootfs":true,"CapDrop":["ALL"],"SecurityOpt":["no-new-privileges:true"],"NetworkMode":"acf-net-acme"},"NetworkingConfig":{"EndpointsConfig":{"acf-net-acme":{"NetworkID":"deadbeef"}}}}`), http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, bytes.NewReader(tc.body)))
			if rec.Code != tc.want {
				t.Fatalf("%s %s = %d, want %d (body=%s)", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestEngineClientThroughSocketProxy(t *testing.T) {
	base := realTempDir(t)
	clientRoot := filepath.Join(base, "acme")
	if err := os.MkdirAll(clientRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	composeFile := "services:\n  cache:\n    image: redis:7-alpine\n"
	if err := os.WriteFile(filepath.Join(clientRoot, "compose.yaml"), []byte(composeFile), 0o644); err != nil {
		t.Fatal(err)
	}
	brokerDir, err := os.MkdirTemp("/tmp", "acf-e2e-bk-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(brokerDir) })
	if realBD, rerr := filepath.EvalSymlinks(brokerDir); rerr == nil {
		brokerDir = realBD
	}
	brokerSock := filepath.Join(brokerDir, "sess-1.sock")
	bln, err := net.Listen("unix", brokerSock)
	if err != nil {
		t.Fatal(err)
	}
	defer bln.Close()

	var (
		mu         sync.Mutex
		nextCtrID  int
		nextExecID int
		pulledPG   bool
		containers = map[string]containerInspectObj{}
		vols       = map[string]volumeObj{}
		nets       = map[string]networkObj{}
		execs      = map[string]struct {
			containerID string
			cmd         []string
		}{}
	)
	findCtr := func(idOrName string) (containerInspectObj, bool) {
		if c, ok := containers[idOrName]; ok {
			return c, true
		}
		for _, c := range containers {
			if strings.TrimPrefix(c.Name, "/") == idOrName {
				return c, true
			}
		}
		return containerInspectObj{}, false
	}
	findNet := func(idOrName string) (networkObj, bool) {
		if n, ok := nets[idOrName]; ok {
			return n, true
		}
		for _, n := range nets {
			if n.ID == idOrName {
				return n, true
			}
		}
		return networkObj{}, false
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := stripAPIVersion(r.URL.Path)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && p == "/_ping":
			_, _ = w.Write([]byte("OK"))
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/images/") && strings.HasSuffix(p, "/json"):
			_, _ = w.Write([]byte(`{"Id":"sha256:ns"}`))
		case r.Method == http.MethodPost && p == "/images/create":
			if r.URL.Query().Get("fromImage") == "postgres" {
				pulledPG = true
			}
			_, _ = w.Write([]byte(`{"status":"Pull complete"}` + "\n"))
		case r.Method == http.MethodGet && p == "/volumes":
			var out []volumeObj
			for _, v := range vols {
				out = append(out, v)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": out})
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/volumes/"):
			name := strings.TrimPrefix(p, "/volumes/")
			v, ok := vols[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(v)
		case r.Method == http.MethodPost && p == "/volumes/create":
			var req volumeObj
			_ = json.NewDecoder(r.Body).Decode(&req)
			vols[req.Name] = req
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(req)
		case r.Method == http.MethodDelete && strings.HasPrefix(p, "/volumes/"):
			delete(vols, strings.TrimPrefix(p, "/volumes/"))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && p == "/networks":
			var out []networkObj
			for _, n := range nets {
				out = append(out, n)
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/networks/"):
			n, ok := findNet(strings.TrimPrefix(p, "/networks/"))
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(n)
		case r.Method == http.MethodPost && p == "/networks/create":
			var req networkObj
			_ = json.NewDecoder(r.Body).Decode(&req)
			req.ID = "id-" + req.Name
			req.Containers = map[string]any{}
			nets[req.Name] = req
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": req.ID})
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/connect"):
			netKey := strings.TrimSuffix(strings.TrimPrefix(p, "/networks/"), "/connect")
			var req struct{ Container string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if n, ok := findNet(netKey); ok {
				if c, cok := findCtr(req.Container); cok {
					if c.NetworkSettings.Networks == nil {
						c.NetworkSettings.Networks = map[string]struct {
							NetworkID string `json:"NetworkID"`
							IPAddress string `json:"IPAddress"`
						}{}
					}
					c.NetworkSettings.Networks[n.Name] = struct {
						NetworkID string `json:"NetworkID"`
						IPAddress string `json:"IPAddress"`
					}{NetworkID: n.ID, IPAddress: "10.88.0.5"}
					containers[c.ID] = c
				}
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/disconnect"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && strings.HasPrefix(p, "/networks/"):
			if n, ok := findNet(strings.TrimPrefix(p, "/networks/")); ok {
				delete(nets, n.Name)
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && p == "/containers/create":
			var req struct {
				Image      string            `json:"Image"`
				User       string            `json:"User"`
				Labels     map[string]string `json:"Labels"`
				HostConfig struct {
					Privileged     bool              `json:"Privileged"`
					ReadonlyRootfs bool              `json:"ReadonlyRootfs"`
					CapDrop        []string          `json:"CapDrop"`
					SecurityOpt    []string          `json:"SecurityOpt"`
					Tmpfs          map[string]string `json:"Tmpfs"`
					Memory         int64             `json:"Memory"`
					PidsLimit      *int64            `json:"PidsLimit"`
					NetworkMode    string            `json:"NetworkMode"`
				} `json:"HostConfig"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Image == "postgres:16-alpine" && !pulledPG {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"No such image: postgres:16-alpine"}`))
				return
			}
			nextCtrID++
			id := "ctr-" + string(rune('a'+nextCtrID))
			name := r.URL.Query().Get("name")
			if name == "" {
				name = id
			}
			c := containerInspectObj{ID: id, Name: "/" + name, Image: req.Image}
			c.Config.Image, c.Config.User, c.Config.Labels = req.Image, req.User, req.Labels
			c.HostConfig.Privileged = req.HostConfig.Privileged
			c.HostConfig.ReadonlyRootfs = req.HostConfig.ReadonlyRootfs
			c.HostConfig.CapDrop = req.HostConfig.CapDrop
			c.HostConfig.SecurityOpt = req.HostConfig.SecurityOpt
			c.HostConfig.Tmpfs = req.HostConfig.Tmpfs
			c.HostConfig.Memory = req.HostConfig.Memory
			c.HostConfig.PidsLimit = req.HostConfig.PidsLimit
			c.HostConfig.NetworkMode = req.HostConfig.NetworkMode
			c.NetworkSettings.Networks = map[string]struct {
				NetworkID string `json:"NetworkID"`
				IPAddress string `json:"IPAddress"`
			}{}
			if req.HostConfig.NetworkMode != "" {
				c.NetworkSettings.Networks[req.HostConfig.NetworkMode] = struct {
					NetworkID string `json:"NetworkID"`
					IPAddress string `json:"IPAddress"`
				}{NetworkID: "id-" + req.HostConfig.NetworkMode, IPAddress: "10.88.0.2"}
			}
			containers[id] = c
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": id})
		case r.Method == http.MethodGet && p == "/containers/json":
			var out []map[string]string
			for _, c := range containers {
				out = append(out, map[string]string{"Id": c.ID})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/json"):
			key := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json")
			c, ok := findCtr(key)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(c)
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/start") && strings.HasPrefix(p, "/containers/"):
			key := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/start")
			if c, ok := findCtr(key); ok {
				c.State.Running, c.State.Status = true, "running"
				containers[c.ID] = c
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/stop") && strings.HasPrefix(p, "/containers/"):
			key := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/stop")
			if c, ok := findCtr(key); ok {
				c.State.Running, c.State.Status = false, "exited"
				containers[c.ID] = c
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/resize") && strings.HasPrefix(p, "/containers/"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/attach") && strings.HasPrefix(p, "/containers/"):
			conn, rw, herr := http.NewResponseController(w).Hijack()
			if herr != nil {
				http.Error(w, herr.Error(), 500)
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\nok")
			_ = rw.Flush()
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/exec") && strings.HasPrefix(p, "/containers/"):
			cid := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/exec")
			var req struct{ Cmd []string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			nextExecID++
			eid := "ex-" + string(rune('a'+nextExecID))
			execs[eid] = struct {
				containerID string
				cmd         []string
			}{containerID: cid, cmd: req.Cmd}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": eid})
		case r.Method == http.MethodPost && strings.HasPrefix(p, "/exec/") && strings.HasSuffix(p, "/start"):
			eid := strings.TrimSuffix(strings.TrimPrefix(p, "/exec/"), "/start")
			ex := execs[eid]
			payload := []byte(`{"ok":true}`)
			if len(ex.cmd) >= 3 && ex.cmd[2] == "set-client" {
				payload = []byte(`{"client_id":"acme","listen_addr":"10.88.0.5:3128","allowlist":["api.anthropic.com:443"]}`)
			}
			hdr := []byte{1, 0, 0, 0, 0, 0, 0, byte(len(payload))}
			_, _ = w.Write(append(hdr, payload...))
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/exec/") && strings.HasSuffix(p, "/json"):
			eid := strings.TrimSuffix(strings.TrimPrefix(p, "/exec/"), "/json")
			ex := execs[eid]
			_ = json.NewEncoder(w).Encode(map[string]any{"ContainerID": ex.containerID, "Running": false, "ExitCode": 0})
		case r.Method == http.MethodDelete && strings.HasPrefix(p, "/containers/"):
			key := strings.TrimPrefix(p, "/containers/")
			if c, ok := findCtr(key); ok {
				delete(containers, c.ID)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := NewSocketProxy(SocketProxyConfig{
		UpstreamURL:     u,
		AllowedRoots:    []string{clientRoot},
		BrokerSocketDir: brokerDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(sp)
	defer proxySrv.Close()

	cli, err := NewEngineClient(EngineInfo{Kind: EngineDockerEngine, SocketPath: "tcp://" + proxySrv.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	res, err := cli.EnsureClientResources(ctx, ClientResourceSpec{ClientID: "acme"})
	if err != nil {
		t.Fatalf("EnsureClientResources: %v", err)
	}
	if _, err := cli.EnsureEgressProxy(ctx, EgressProxySpec{Image: "egress:local"}); err != nil {
		t.Fatalf("EnsureEgressProxy: %v", err)
	}
	ep, err := cli.ConfigureEgressClientWithHostPorts(ctx, "", "acme", res.NetworkName, []string{"api.anthropic.com:443"}, []int{5432})
	if err != nil || ep.ListenAddr != "10.88.0.5:3128" {
		t.Fatalf("ConfigureEgressClientWithHostPorts: ep=%+v err=%v", ep, err)
	}
	sess, err := cli.StartSessionContainer(ctx, SessionContainerSpec{
		SessionID: "sess-1", ClientID: "acme", Harness: "claude", Image: "ghcr.io/org/session:1",
		ClientRoot: clientRoot, NetworkName: res.NetworkName, LoginVolume: res.LoginVolumes["claude"], CacheVolume: res.CacheVolume,
		BrokerSocketPath: brokerSock, BrokerToken: "tok-1",
		Limits: SessionLimits{MemoryMB: 256, CPUs: 1, PIDs: 64},
	})
	if err != nil {
		t.Fatalf("StartSessionContainer: %v", err)
	}
	if rw, err := cli.AttachContainerTTY(ctx, sess.ID); err != nil {
		t.Fatalf("AttachContainerTTY: %v", err)
	} else {
		_ = rw.Close()
	}
	if err := cli.ResizeContainerTTY(ctx, sess.ID, 120, 40); err != nil {
		t.Fatalf("ResizeContainerTTY: %v", err)
	}
	if _, err := cli.StartServiceContainer(ctx, ServiceContainerSpec{SessionID: "sess-1", ClientID: "acme", Name: "pg", Kind: ServicePostgres}); err != nil {
		t.Fatalf("StartServiceContainer (with pull): %v", err)
	}
	if err := cli.ConnectSessionServiceNetwork(ctx, sess.ID, "acme", "sess-1"); err != nil {
		t.Fatalf("ConnectSessionServiceNetwork: %v", err)
	}
	if err := cli.StopSessionServices(ctx, "sess-1"); err != nil {
		t.Fatalf("StopSessionServices: %v", err)
	}
	if _, err := cli.StartComposeStack(ctx, ComposeStackSpec{ClientID: "acme", SessionID: "sess-2", ClientRoot: clientRoot, RepoDir: clientRoot}); err != nil {
		t.Fatalf("StartComposeStack: %v", err)
	}
	if err := cli.StopComposeStack(ctx, "acme", "sess-2"); err != nil {
		t.Fatalf("StopComposeStack: %v", err)
	}
	if ok, err := ImageExistsAPI(ctx, cli.http, "ghcr.io/org/session:1"); err != nil || !ok {
		t.Fatalf("ImageExistsAPI(namespaced) = (%v, %v)", ok, err)
	}
	if err := cli.StopSessionContainer(ctx, sess.ID); err != nil {
		t.Fatalf("StopSessionContainer: %v", err)
	}
	if err := cli.RemoveClientResources(ctx, "acme", RemoveOptions{IncludeLoginVolumes: true}); err != nil {
		t.Fatalf("RemoveClientResources: %v", err)
	}
}
