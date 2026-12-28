package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tempRoot(t *testing.T) string {
	t.Helper()
	if d, err := os.MkdirTemp("/tmp", "acf-rt-*"); err == nil {
		t.Cleanup(func() { _ = os.RemoveAll(d) })
		return d
	}
	return t.TempDir()
}

func fakeEngine(t *testing.T, sock, ver, info, hdr string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(sock), 0o755)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen %s: %v", sock, err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hdr != "" {
			w.Header().Set("Server", hdr)
		}
		body := map[string]string{"/version": ver, "/info": info}[r.URL.Path]
		if body == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(body))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

func writeCtx(home, cur, name, host string) {
	metaDir := filepath.Join(home, ".docker/contexts/meta/c1")
	_ = os.MkdirAll(metaDir, 0o755)
	if cur != "" {
		_ = os.WriteFile(filepath.Join(home, ".docker/config.json"), []byte(fmt.Sprintf(`{"currentContext":%q}`, cur)), 0o600)
	}
	if name != "" {
		_ = os.WriteFile(filepath.Join(metaDir, "meta.json"), []byte(fmt.Sprintf(`{"Name":%q,"Endpoints":{"docker":{"Host":%q}}}`, name, host)), 0o600)
	}
}

func mkOpts(goos, goarch, home, set, dh, xdg, sysRoot string) DiscoverOptions {
	env := map[string]string{"DOCKER_HOST": dh, "XDG_RUNTIME_DIR": xdg}
	return DiscoverOptions{
		GOOS: goos, GOARCH: goarch, HomeDir: home,
		FactorySetting: set, sysRoot: sysRoot,
		Getenv: func(k string) string { return env[k] },
	}
}

func TestDiscoverPrecedenceAndFailClosed(t *testing.T) {
	dir := tempRoot(t)
	home := filepath.Join(dir, "h")
	sSet, sEnv := filepath.Join(dir, "s.sock"), filepath.Join(dir, "e.sock")
	sCtx, sKnown := filepath.Join(dir, "c.sock"), filepath.Join(dir, "var/run/docker.sock")
	for _, tc := range [][2]string{{sSet, "1.0"}, {sEnv, "2.0"}, {sCtx, "3.0"}, {sKnown, "4.0"}} {
		fakeEngine(t, tc[0], fmt.Sprintf(`{"Version":%q,"Os":"linux","Arch":"amd64"}`, tc[1]), `{"MemTotal":4096}`, "")
	}
	writeCtx(home, "custom", "custom", "unix://"+sCtx)
	opts := mkOpts("linux", "amd64", home, sSet, "unix://"+sEnv, "", dir)
	steps := []struct {
		ver, sock string
		advance   func()
	}{
		{"1.0", sSet, func() { opts.FactorySetting = "" }},
		{"2.0", sEnv, func() { opts.Getenv = func(string) string { return "" } }},
		{"3.0", sCtx, func() { writeCtx(home, "default", "", "") }},
		{"4.0", sKnown, func() {}},
	}
	for i, s := range steps {
		if info, err := DiscoverEngine(context.Background(), opts); err != nil || info.Version != s.ver || info.SocketPath != s.sock {
			t.Fatalf("step %d: got (%+v, %v); want %s @ %s", i, info, err, s.ver, s.sock)
		}
		s.advance()
	}

	sVer500, sInfo500, sEmpty := filepath.Join(dir, "ver500.sock"), filepath.Join(dir, "info500.sock"), filepath.Join(dir, "empty.sock")
	fakeEngine(t, sVer500, "", `{"MemTotal":1}`, "")
	fakeEngine(t, sInfo500, `{"Version":"27.0.0"}`, "", "")
	fakeEngine(t, sEmpty, `{}`, `{"MemTotal":1}`, "")
	badCfgHome, missingCtxHome := filepath.Join(dir, "badcfg"), filepath.Join(dir, "missctx")
	_ = os.MkdirAll(filepath.Join(badCfgHome, ".docker"), 0o755)
	_ = os.WriteFile(filepath.Join(badCfgHome, ".docker/config.json"), []byte("{bad"), 0o600)
	writeCtx(missingCtxHome, "ghost", "", "")

	unavailCases := []DiscoverOptions{
		mkOpts("linux", "amd64", home, filepath.Join(dir, "no.sock"), "", "", dir),
		mkOpts("linux", "amd64", home, "", "unix://"+filepath.Join(dir, "no.sock"), "", dir),
		mkOpts("linux", "amd64", home, "ftp://127.0.0.1:2375", "", "", dir),
		mkOpts("linux", "amd64", home, "tcp://127.0.0.1", "", "", dir),
		mkOpts("linux", "amd64", home, "rel.sock", "", "", dir),
		mkOpts("linux", "amd64", home, sVer500, "", "", dir),
		mkOpts("linux", "amd64", home, sInfo500, "", "", dir),
		mkOpts("linux", "amd64", home, sEmpty, "", "", dir),
		mkOpts("linux", "amd64", badCfgHome, "", "", "", dir),
		mkOpts("linux", "amd64", missingCtxHome, "", "", "", dir),
	}
	for _, o := range unavailCases {
		if _, err := DiscoverEngine(context.Background(), o); !errors.Is(err, ErrEngineUnavailable) {
			t.Errorf("opts %+v err = %v; want ErrEngineUnavailable", o, err)
		}
	}
	for _, p := range [][2]string{{"windows", "amd64"}, {"darwin", "amd64"}} {
		if _, err := DiscoverEngine(context.Background(), mkOpts(p[0], p[1], "", "", "", "", "")); !errors.Is(err, ErrUnsupportedPlatform) {
			t.Fatalf("%s/%s err = %v; want ErrUnsupportedPlatform", p[0], p[1], err)
		}
	}
	e := tempRoot(t)
	if _, err := DiscoverEngine(context.Background(), mkOpts("linux", "amd64", filepath.Join(e, "h"), "", "", filepath.Join(e, "xdg"), e)); !errors.Is(err, ErrEngineUnavailable) || !strings.Contains(err.Error(), "docker.sock") || !strings.Contains(err.Error(), "podman.sock") {
		t.Fatalf("missing linux err = %v", err)
	}
	if _, err := DiscoverEngine(context.Background(), mkOpts("darwin", "arm64", filepath.Join(e, "h"), "", "", "", "")); !errors.Is(err, ErrEngineUnavailable) || !strings.Contains(err.Error(), "desktop-linux") || !strings.Contains(err.Error(), "docker.sock") {
		t.Fatalf("missing macOS err = %v", err)
	}
}

func TestDiscoverMacOSAndLinuxEngines(t *testing.T) {
	dir := tempRoot(t)
	h1, ctxSock := filepath.Join(dir, "h1"), filepath.Join(dir, "dd.sock")
	fakeEngine(t, ctxSock, `{"Platform":{"Name":"Docker Desktop 4.36"},"Version":"27.3.1","Os":"linux","Arch":"arm64"}`, `{"OperatingSystem":"Docker Desktop","MemTotal":17179869184}`, "")
	writeCtx(h1, "desktop-linux", "desktop-linux", "unix://"+ctxSock)
	if info, err := DiscoverEngine(context.Background(), mkOpts("darwin", "arm64", h1, "", "", "", "")); err != nil || info.Kind != EngineDockerDesktop || info.Version != "27.3.1" || info.OS != "linux" || info.Arch != "arm64" || info.TotalMemory != 17179869184 {
		t.Fatalf("desktop-linux active context = (%+v, %v)", info, err)
	}
	// Step 4 macOS: desktop-linux context found when config.json is absent.
	hStep4 := filepath.Join(dir, "h-step4")
	writeCtx(hStep4, "", "desktop-linux", "unix://"+ctxSock)
	if info, err := DiscoverEngine(context.Background(), mkOpts("darwin", "arm64", hStep4, "", "", "", "")); err != nil || info.Kind != EngineDockerDesktop || info.SocketPath != ctxSock {
		t.Fatalf("desktop-linux step 4 = (%+v, %v)", info, err)
	}
	h2, runSock := filepath.Join(dir, "h2"), filepath.Join(dir, "h2/.docker/run/docker.sock")
	fakeEngine(t, runSock, `{"Version":"27.3.2","Os":"linux","Arch":"arm64"}`, `{"OperatingSystem":"Docker Desktop","MemTotal":8589934592}`, "")
	if info, err := DiscoverEngine(context.Background(), mkOpts("darwin", "arm64", h2, "", "", "", "")); err != nil || info.Kind != EngineDockerDesktop || info.SocketPath != runSock {
		t.Fatalf("macOS known socket = (%+v, %v)", info, err)
	}

	neutralSock := filepath.Join(dir, "generic.sock")
	fakeEngine(t, neutralSock, `{"Platform":{"Name":"Docker Engine"},"Version":"27.0.0","Os":"linux","Arch":"arm64"}`, `{"OperatingSystem":"Ubuntu 24.04","MemTotal":4096}`, "")
	// Broken symlink at macOS known socket ~/.docker/run/docker.sock -> Colima must fail closed as ErrUnsupportedEngine.
	hSym := filepath.Join(dir, "hsym")
	_ = os.MkdirAll(filepath.Join(hSym, ".docker/run"), 0o755)
	_ = os.Symlink(filepath.Join(dir, ".colima/default/docker.sock"), filepath.Join(hSym, ".docker/run/docker.sock"))

	refused := []DiscoverOptions{
		mkOpts("darwin", "arm64", h2, neutralSock, "", "", ""),
		mkOpts("darwin", "arm64", hSym, "", "", "", ""),
	}
	for _, bad := range []string{"colima", "orbstack"} {
		hBad, badSock := filepath.Join(dir, "h-"+bad), filepath.Join(dir, "."+bad+"/docker.sock")
		writeCtx(hBad, bad, bad, "unix://"+badSock)
		refused = append(refused,
			mkOpts("darwin", "arm64", hBad, "", "", "", ""),
			mkOpts("darwin", "arm64", h2, "", "unix://"+badSock, "", ""),
			mkOpts("darwin", "arm64", h2, badSock, "", "", ""),
		)
	}
	for _, o := range refused {
		if _, err := DiscoverEngine(context.Background(), o); !errors.Is(err, ErrUnsupportedEngine) || !strings.Contains(err.Error(), "desktop-linux") {
			t.Errorf("mac refusal %+v err = %v; want ErrUnsupportedEngine naming desktop-linux", o, err)
		}
	}

	linuxCases := []struct {
		arch, rel, ver, info, hdr string
		want                      EngineKind
	}{
		{"amd64", "var/run/docker.sock", `{"Platform":{"Name":"Docker Engine"},"Version":"27.2.0","Os":"linux","Arch":"amd64"}`, `{"Name":"podman-host","MemTotal":16000000000}`, "", EngineDockerEngine},
		{"arm64", "xdg/docker.sock", `{"Platform":{"Name":"Docker Engine"},"Version":"27.2.1","Os":"linux","Arch":"arm64"}`, `{"MemTotal":8000000000}`, "", EngineDockerEngine},
		{"amd64", "xdg/podman/podman.sock", `{"Components":[{"Name":"Podman Engine"}],"Version":"5.2.0","Os":"linux","Arch":"amd64"}`, `{"MemTotal":16000000000}`, "Libpod/5.2.0", EnginePodman},
		{"arm64", "run/podman/podman.sock", `{"Version":"5.2.1","Os":"linux","Arch":"arm64"}`, `{"MemTotal":16000000000}`, "", EnginePodman},
	}
	for _, tc := range linuxCases {
		d := tempRoot(t)
		sock := filepath.Join(d, tc.rel)
		fakeEngine(t, sock, tc.ver, tc.info, tc.hdr)
		info, err := DiscoverEngine(context.Background(), mkOpts("linux", tc.arch, filepath.Join(d, "h"), "", "", filepath.Join(d, "xdg"), d))
		if err != nil || info.Kind != tc.want || info.SocketPath != sock {
			t.Fatalf("%s (%s): got (%+v, %v); want %s @ %s", tc.rel, tc.arch, info, err, tc.want, sock)
		}
	}
	// Ancestor directory named "podman" must not misclassify Docker Engine.
	podDirSock := filepath.Join(dir, "podman/docker.sock")
	fakeEngine(t, podDirSock, `{"Platform":{"Name":"Docker Engine"},"Version":"27.2.2","Os":"linux","Arch":"amd64"}`, `{"MemTotal":8000000000}`, "")
	if info, err := DiscoverEngine(context.Background(), mkOpts("linux", "amd64", "", podDirSock, "", "", "")); err != nil || info.Kind != EngineDockerEngine {
		t.Fatalf("podman parent dir = (%+v, %v); want docker-engine", info, err)
	}
}

func TestDiscoverTCPEngine(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]string{
			"/version": `{"Platform":{"Name":"Docker Engine"},"Version":"27.4.0","Os":"linux","Arch":"amd64"}`,
			"/info":    `{"MemTotal":8000000000}`,
		}[r.URL.Path]
		if body == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(body))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	wantSock := "tcp://" + ln.Addr().String()
	info, err := DiscoverEngine(context.Background(), mkOpts("linux", "amd64", "", "", wantSock, "", ""))
	if err != nil {
		t.Fatalf("DiscoverEngine(%q): %v", wantSock, err)
	}
	if info.Kind != EngineDockerEngine || info.Version != "27.4.0" || info.SocketPath != wantSock {
		t.Fatalf("DiscoverEngine(%q) = %+v; want docker-engine 27.4.0 @ %s", wantSock, info, wantSock)
	}
}
