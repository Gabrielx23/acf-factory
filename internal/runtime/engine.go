package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type EngineKind string

const (
	EngineDockerDesktop EngineKind = "docker-desktop"
	EngineDockerEngine  EngineKind = "docker-engine"
	EnginePodman        EngineKind = "podman"
)

var (
	ErrUnsupportedPlatform = errors.New("unsupported platform")
	ErrUnsupportedEngine   = errors.New("unsupported container engine")
	ErrEngineUnavailable   = errors.New("container engine unavailable")
)

type EngineInfo struct {
	Kind        EngineKind `json:"kind"`
	SocketPath  string     `json:"socket_path"`
	Version     string     `json:"version"`
	OS          string     `json:"os"`
	Arch        string     `json:"arch"`
	TotalMemory int64      `json:"total_memory_bytes"`
}

type DiscoverOptions struct {
	FactorySetting, GOOS, GOARCH, HomeDir string
	Getenv                                func(string) string
	sysRoot                               string
}

func DiscoverEngine(ctx context.Context, opts DiscoverOptions) (EngineInfo, error) {
	goos, goarch := cmp.Or(opts.GOOS, runtime.GOOS), cmp.Or(opts.GOARCH, runtime.GOARCH)
	if !((goos == "darwin" && goarch == "arm64") || (goos == "linux" && (goarch == "amd64" || goarch == "arm64"))) {
		return EngineInfo{}, fmt.Errorf("%w: %s/%s (supported: darwin/arm64 Docker Desktop; linux/amd64, linux/arm64 Docker Engine or Podman)", ErrUnsupportedPlatform, goos, goarch)
	}
	getenv, home := opts.Getenv, opts.HomeDir
	if getenv == nil {
		getenv = os.Getenv
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	inspect := func(src, raw string) (EngineInfo, error) {
		netw, addr, canonical, err := parseEngineEndpoint(raw)
		if err != nil {
			return EngineInfo{}, fmt.Errorf("%w: %s %q: %w", ErrEngineUnavailable, src, raw, err)
		}
		info, err := queryEngine(ctx, goos, netw, addr, canonical)
		if err != nil && !errors.Is(err, ErrUnsupportedEngine) {
			return EngineInfo{}, fmt.Errorf("%w: %s (%s): %w", ErrEngineUnavailable, src, canonical, err)
		}
		return info, err
	}
	for _, cfg := range [][2]string{{"factory setting", opts.FactorySetting}, {"DOCKER_HOST", getenv("DOCKER_HOST")}} {
		if v := strings.TrimSpace(cfg[1]); v != "" {
			return inspect(cfg[0], v)
		}
	}
	dockerDir := filepath.Join(home, ".docker")
	if home != "" {
		b, err := os.ReadFile(filepath.Join(dockerDir, "config.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return EngineInfo{}, fmt.Errorf("%w: %w", ErrEngineUnavailable, err)
		}
		var cfg struct{ CurrentContext string }
		if err == nil {
			if err = json.Unmarshal(b, &cfg); err != nil {
				return EngineInfo{}, fmt.Errorf("%w: parse config.json: %w", ErrEngineUnavailable, err)
			}
		}
		if name := strings.TrimSpace(cfg.CurrentContext); name != "" && name != "default" {
			if goos == "darwin" && name != "desktop-linux" {
				return EngineInfo{}, macRefusalErr(fmt.Sprintf("active Docker context %q", name))
			}
			host, err := findContextHost(dockerDir, name)
			if err != nil {
				return EngineInfo{}, fmt.Errorf("%w: %w", ErrEngineUnavailable, err)
			}
			return inspect("Docker context "+name, host)
		}
	}
	var candidates, errs []string
	target := "Docker Engine or Podman"
	if goos == "darwin" {
		target = "Docker Desktop (desktop-linux context / ~/.docker/run/docker.sock)"
		if home != "" {
			def := filepath.Join(home, ".docker/run/docker.sock")
			if h, err := findContextHost(dockerDir, "desktop-linux"); err == nil {
				if s, err := parseUnixSocket(h); err == nil && s != def {
					candidates = append(candidates, s)
				}
			}
			candidates = append(candidates, def)
		}
	} else {
		candidates = append(candidates, filepath.Join(opts.sysRoot, "/var/run/docker.sock"))
		if xdg := strings.TrimSpace(getenv("XDG_RUNTIME_DIR")); xdg != "" {
			candidates = append(candidates, filepath.Join(xdg, "docker.sock"), filepath.Join(xdg, "podman/podman.sock"))
		}
		candidates = append(candidates, filepath.Join(opts.sysRoot, "/run/podman/podman.sock"))
	}
	for _, sock := range candidates {
		if info, err := queryEngine(ctx, goos, "unix", sock, sock); err == nil || errors.Is(err, ErrUnsupportedEngine) {
			return info, err
		} else {
			errs = append(errs, fmt.Sprintf("%s (%v)", sock, err))
		}
	}
	return EngineInfo{}, fmt.Errorf("%w: no running %s found; checked %s", ErrEngineUnavailable, target, cmp.Or(strings.Join(errs, "; "), "no candidate sockets"))
}

func parseEngineEndpoint(raw string) (network, addr, canonical string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, '\x00') {
		return "", "", "", errors.New("socket or endpoint path must not be empty")
	}
	if scheme, rest, ok := strings.Cut(trimmed, "://"); ok {
		switch strings.ToLower(scheme) {
		case "unix":
			trimmed = strings.TrimSpace(rest)
		case "tcp":
			u, err := url.Parse(trimmed)
			if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
				return "", "", "", fmt.Errorf("malformed tcp:// endpoint %q", raw)
			}
			host, port, err := net.SplitHostPort(u.Host)
			p, perr := strconv.Atoi(port)
			if err != nil || strings.TrimSpace(host) == "" || perr != nil || p < 1 || p > 65535 {
				return "", "", "", fmt.Errorf("malformed tcp:// endpoint %q", raw)
			}
			return "tcp", u.Host, "tcp://" + u.Host, nil
		default:
			return "", "", "", fmt.Errorf("unsupported engine endpoint scheme %q", scheme)
		}
	}
	if !filepath.IsAbs(trimmed) {
		return "", "", "", errors.New("socket path must be absolute")
	}
	clean := filepath.Clean(trimmed)
	return "unix", clean, clean, nil
}

func parseUnixSocket(raw string) (string, error) {
	netw, addr, _, err := parseEngineEndpoint(raw)
	if err != nil {
		return "", err
	}
	if netw != "unix" {
		return "", fmt.Errorf("only unix:// sockets are supported, got %q", netw)
	}
	return addr, nil
}

func findContextHost(dockerDir, name string) (string, error) {
	matches, _ := filepath.Glob(filepath.Join(dockerDir, "contexts/meta/*/meta.json"))
	for _, p := range matches {
		var m struct {
			Name      string
			Endpoints map[string]struct{ Host string }
		}
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &m) == nil && m.Name == name && strings.TrimSpace(m.Endpoints["docker"].Host) != "" {
			return strings.TrimSpace(m.Endpoints["docker"].Host), nil
		}
	}
	return "", fmt.Errorf("Docker context %q not found in %s", name, filepath.Join(dockerDir, "contexts/meta"))
}

func macRefusalErr(subject string) error {
	return fmt.Errorf("%w: refusing %s on macOS; Phase 1 supports only Docker Desktop (context \"desktop-linux\"), not Colima or OrbStack — switch with `docker context use desktop-linux`", ErrUnsupportedEngine, subject)
}

func queryEngine(ctx context.Context, goos, netw, addr, canonical string) (EngineInfo, error) {
	if goos == "darwin" && netw == "unix" {
		r, err := filepath.EvalSymlinks(addr)
		if err != nil {
			r, _ = os.Readlink(addr)
		}
		if p := strings.ToLower(addr + " " + r); strings.Contains(p, "colima") || strings.Contains(p, "orbstack") {
			return EngineInfo{}, macRefusalErr(fmt.Sprintf("socket %q", addr))
		}
	}
	tr := &http.Transport{DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(dctx, netw, addr)
	}}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	var ver struct {
		Platform          struct{ Name string }
		Components        []struct{ Name string }
		Version, OS, Arch string
	}
	var info struct {
		OperatingSystem, OSType, Architecture string
		MemTotal                              int64
	}
	var srvHdr string
	get := func(path string, dst any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
		var resp *http.Response
		if err == nil {
			resp, err = c.Do(req)
		}
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %s: HTTP %d", path, resp.StatusCode)
		}
		srvHdr += " " + resp.Header.Get("Server")
		return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dst)
	}
	if err := get("/version", &ver); err != nil || strings.TrimSpace(ver.Version) == "" {
		return EngineInfo{}, cmp.Or(err, errors.New("empty version from Docker Engine API"))
	}
	if err := get("/info", &info); err != nil {
		return EngineInfo{}, err
	}
	meta := strings.ToLower(ver.Platform.Name + " " + info.OperatingSystem + srvHdr)
	for _, comp := range ver.Components {
		meta += " " + strings.ToLower(comp.Name)
	}
	kind := EngineDockerEngine
	if goos == "darwin" {
		if !strings.Contains(meta, "docker desktop") || strings.Contains(meta, "colima") || strings.Contains(meta, "orbstack") {
			return EngineInfo{}, macRefusalErr(fmt.Sprintf("non-Docker-Desktop engine at %s", canonical))
		}
		kind = EngineDockerDesktop
	} else if strings.Contains(meta, "podman") || strings.Contains(meta, "libpod") || (netw == "unix" && strings.Contains(strings.ToLower(filepath.Base(addr)), "podman")) {
		kind = EnginePodman
	} else if strings.Contains(meta, "docker desktop") {
		kind = EngineDockerDesktop
	}
	return EngineInfo{Kind: kind, SocketPath: canonical, Version: ver.Version, OS: cmp.Or(ver.OS, info.OSType), Arch: cmp.Or(ver.Arch, info.Architecture), TotalMemory: info.MemTotal}, nil
}
