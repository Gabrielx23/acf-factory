package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	apiVersionPrefixRe = regexp.MustCompile(`^/v[0-9]+(?:\.[0-9]+)?/`)
	brokerSocketFileRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}\.sock$`)
)

const (
	defaultMaxCreateBodyBytes int64 = 1 << 20
	brokerSocketMountTarget         = "/run/acf-git-broker/broker.sock"
)

type SocketProxyConfig struct {
	UpstreamSocket  string
	UpstreamURL     *url.URL
	Transport       http.RoundTripper
	AllowedRoots    []string
	BrokerSocketDir string
	MaxBodyBytes    int64
}

type SocketProxy struct {
	allowedRoots    []string
	brokerSocketDir string
	maxBodyBytes    int64
	proxy           *httputil.ReverseProxy
	upstreamURL     *url.URL
	upstreamHTTP    *http.Client
}

func NewSocketProxy(cfg SocketProxyConfig) (*SocketProxy, error) {
	roots := make([]string, 0, len(cfg.AllowedRoots))
	for _, r := range cfg.AllowedRoots {
		if r = strings.TrimSpace(r); r == "" {
			continue
		}
		if strings.ContainsRune(r, '\x00') || !filepath.IsAbs(r) {
			return nil, fmt.Errorf("allowed root %q must be absolute", r)
		}
		clean := filepath.Clean(r)
		if clean == "/" {
			return nil, errors.New("refusing '/' as allowed root")
		}
		canon, err := canonicalizePathPrefix(clean)
		if err != nil {
			return nil, fmt.Errorf("allowed root %q: %w", r, err)
		}
		if canon == "/" {
			return nil, errors.New("refusing '/' as allowed root")
		}
		roots = append(roots, canon)
	}
	var brokerDir string
	if bd := strings.TrimSpace(cfg.BrokerSocketDir); bd != "" {
		if strings.ContainsRune(bd, '\x00') || !filepath.IsAbs(bd) {
			return nil, fmt.Errorf("broker socket dir %q must be absolute", cfg.BrokerSocketDir)
		}
		clean := filepath.Clean(bd)
		if clean == "/" {
			return nil, errors.New("refusing '/' as broker socket dir")
		}
		canon, err := canonicalizePathPrefix(clean)
		if err != nil {
			return nil, fmt.Errorf("broker socket dir %q: %w", cfg.BrokerSocketDir, err)
		}
		if canon == "/" {
			return nil, errors.New("refusing '/' as broker socket dir")
		}
		brokerDir = canon
	}
	target, tr := cfg.UpstreamURL, cfg.Transport
	if target == nil {
		target = &url.URL{Scheme: "http", Host: "docker"}
		if tr == nil {
			sock, err := parseUnixSocket(cfg.UpstreamSocket)
			if err != nil {
				return nil, fmt.Errorf("invalid upstream socket %q: %w", cfg.UpstreamSocket, err)
			}
			tr = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sock)
			}}
		}
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = defaultMaxCreateBodyBytes
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	if tr != nil {
		rp.Transport = tr
	}
	rp.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		writeDockerError(w, http.StatusBadGateway, fmt.Sprintf("upstream docker socket error: %v", err))
	}
	return &SocketProxy{
		allowedRoots:    roots,
		brokerSocketDir: brokerDir,
		maxBodyBytes:    cfg.MaxBodyBytes,
		proxy:           rp,
		upstreamURL:     target,
		upstreamHTTP:    &http.Client{Transport: tr, Timeout: 5 * time.Second},
	}, nil
}

func hasPathTraversal(rawPath, escapedPath string) bool {
	if strings.Contains(strings.ToLower(escapedPath), "%2e%2e") {
		return true
	}
	for _, seg := range strings.Split(rawPath, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func (p *SocketProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if hasPathTraversal(r.URL.Path, r.URL.EscapedPath()) {
		writeDockerError(w, http.StatusForbidden, "path traversal forbidden")
		return
	}
	stripped := stripAPIVersion(r.URL.Path)
	body, status, err := p.authorizeRequest(r, stripped)
	if err != nil {
		writeDockerError(w, status, err.Error())
		return
	}
	if body != nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.TransferEncoding = nil
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	}
	p.proxy.ServeHTTP(w, r)
}

func (p *SocketProxy) authorizeRequest(r *http.Request, stripped string) ([]byte, int, error) {
	// Read-only metadata endpoints.
	if r.Method == http.MethodGet {
		switch stripped {
		case "/_ping", "/version", "/info", "/containers/json", "/volumes", "/networks":
			return nil, 0, nil
		}
		if _, ok := matchImageJSONPath(stripped); ok {
			return nil, 0, nil
		}
		if id, ok := matchExecJSONPath(stripped); ok {
			st, err := p.verifyExecManagedStatus(r.Context(), id)
			return nil, st, err
		}
		if name, ok := matchVolumePath(stripped); ok {
			st, err := p.verifyVolumeManaged(r.Context(), name)
			return nil, st, err
		}
		if name, ok := matchNetworkPath(stripped); ok {
			st, err := p.verifyNetworkManaged(r.Context(), name, true)
			return nil, st, err
		}
		if id, ok := matchContainerJSONPath(stripped); ok {
			st, err := p.verifyContainerManaged(r.Context(), id, true)
			return nil, st, err
		}
		return nil, http.StatusForbidden, fmt.Errorf("forbidden docker endpoint %s %s", r.Method, stripped)
	}

	if r.Method == http.MethodPost {
		switch stripped {
		case "/containers/create":
			return p.inspectContainerCreate(r)
		case "/volumes/create":
			return p.inspectVolumeCreate(r)
		case "/networks/create":
			return p.inspectNetworkCreate(r)
		case "/images/create":
			return p.inspectImageCreate(r)
		}
		if id, ok := matchContainerExecPath(stripped); ok {
			if st, err := p.verifyContainerManaged(r.Context(), id, false); err != nil {
				return nil, st, err
			}
			return p.inspectContainerExec(r)
		}
		if id, ok := matchContainerActionPath(stripped); ok {
			if st, err := p.verifyContainerManaged(r.Context(), id, false); err != nil {
				return nil, st, err
			}
			return nil, 0, nil
		}
		if id, ok := matchExecStartPath(stripped); ok {
			if st, err := p.verifyExecManagedStatus(r.Context(), id); err != nil {
				return nil, st, err
			}
			return nil, 0, nil
		}
		if name, action, ok := matchNetworkActionPath(stripped); ok {
			return p.inspectNetworkConnectDisconnect(r, name, action)
		}
		return nil, http.StatusForbidden, fmt.Errorf("forbidden docker endpoint %s %s", r.Method, stripped)
	}

	if r.Method == http.MethodDelete {
		if id, ok := matchContainerPath(stripped); ok {
			st, err := p.verifyContainerManaged(r.Context(), id, true)
			return nil, st, err
		}
		if name, ok := matchVolumePath(stripped); ok {
			st, err := p.verifyVolumeManaged(r.Context(), name)
			return nil, st, err
		}
		if name, ok := matchNetworkPath(stripped); ok {
			st, err := p.verifyNetworkManaged(r.Context(), name, true)
			return nil, st, err
		}
		return nil, http.StatusForbidden, fmt.Errorf("forbidden docker endpoint %s %s", r.Method, stripped)
	}

	return nil, http.StatusForbidden, fmt.Errorf("forbidden docker endpoint %s %s", r.Method, stripped)
}

func (p *SocketProxy) upstreamGetJSON(ctx context.Context, apiPath string, dst any) (int, error) {
	u := *p.upstreamURL
	u.Path = path.Join(p.upstreamURL.Path, apiPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return http.StatusBadGateway, err
	}
	resp, err := p.upstreamHTTP.Do(req)
	if err != nil {
		return http.StatusBadGateway, fmt.Errorf("upstream docker socket error: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return http.StatusNotFound, nil
	}
	if resp.StatusCode != http.StatusOK {
		return http.StatusBadGateway, fmt.Errorf("upstream %s returned HTTP %d", apiPath, resp.StatusCode)
	}
	if dst != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dst); err != nil {
			return http.StatusBadGateway, fmt.Errorf("decode upstream %s: %w", apiPath, err)
		}
	}
	return http.StatusOK, nil
}

func (p *SocketProxy) verifyContainerManaged(ctx context.Context, id string, allowNotFound bool) (int, error) {
	return p.verifyContainerPolicy(ctx, id, allowNotFound, false)
}

func (p *SocketProxy) verifyContainerPolicy(ctx context.Context, id string, allowNotFound, requireReadonlyRootfs bool) (int, error) {
	var cur struct {
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
		HostConfig struct {
			ReadonlyRootfs bool `json:"ReadonlyRootfs"`
		} `json:"HostConfig"`
	}
	code, err := p.upstreamGetJSON(ctx, "/containers/"+url.PathEscape(id)+"/json", &cur)
	if err != nil {
		return code, err
	}
	if code == http.StatusNotFound {
		if allowNotFound {
			return http.StatusNotFound, errors.New("container not found")
		}
		return http.StatusForbidden, fmt.Errorf("refusing operation on unknown or unmanaged container %q", id)
	}
	if cur.Config.Labels[LabelManaged] != "true" {
		return http.StatusForbidden, fmt.Errorf("refusing operation on unmanaged container %q", id)
	}
	if requireReadonlyRootfs && !cur.HostConfig.ReadonlyRootfs {
		return http.StatusForbidden, fmt.Errorf("refusing network connect for writable-root container %q", id)
	}
	return 0, nil
}

func (p *SocketProxy) verifyExecManagedStatus(ctx context.Context, execID string) (int, error) {
	var ex struct {
		ContainerID string `json:"ContainerID"`
	}
	code, err := p.upstreamGetJSON(ctx, "/exec/"+url.PathEscape(execID)+"/json", &ex)
	if err != nil {
		return code, err
	}
	if code == http.StatusNotFound || strings.TrimSpace(ex.ContainerID) == "" {
		return http.StatusForbidden, fmt.Errorf("refusing operation on unknown exec %q", execID)
	}
	return p.verifyContainerManaged(ctx, ex.ContainerID, false)
}

func (p *SocketProxy) verifyVolumeManaged(ctx context.Context, name string) (int, error) {
	var vol struct {
		Labels map[string]string `json:"Labels"`
	}
	code, err := p.upstreamGetJSON(ctx, "/volumes/"+url.PathEscape(name), &vol)
	if err != nil {
		return code, err
	}
	if code == http.StatusNotFound {
		return http.StatusNotFound, errors.New("volume not found")
	}
	if vol.Labels[LabelManaged] != "true" {
		return http.StatusForbidden, fmt.Errorf("refusing operation on unmanaged volume %q", name)
	}
	return 0, nil
}

func isAllowedManagedNetworkName(name string) bool {
	return (strings.HasPrefix(name, "acf-net-") || strings.HasPrefix(name, "acf-svc-net-")) &&
		containerNameRe.MatchString(name) && !strings.Contains(name, "..")
}

func (p *SocketProxy) verifyNetworkManaged(ctx context.Context, idOrName string, allowNotFound bool) (int, error) {
	if idOrName == "" || !containerNameRe.MatchString(idOrName) || strings.Contains(idOrName, "..") {
		return http.StatusForbidden, fmt.Errorf("refusing operation on invalid network identifier %q", idOrName)
	}
	var nw struct {
		Name     string            `json:"Name"`
		Internal bool              `json:"Internal"`
		Labels   map[string]string `json:"Labels"`
	}
	code, err := p.upstreamGetJSON(ctx, "/networks/"+url.PathEscape(idOrName), &nw)
	if err != nil {
		return code, err
	}
	if code == http.StatusNotFound {
		if allowNotFound && isAllowedManagedNetworkName(idOrName) {
			return http.StatusNotFound, errors.New("network not found")
		}
		return http.StatusForbidden, fmt.Errorf("refusing operation on unknown or unmanaged network %q", idOrName)
	}
	netName := cmp.Or(nw.Name, idOrName)
	if !isAllowedManagedNetworkName(netName) || nw.Labels[LabelManaged] != "true" || !nw.Internal {
		return http.StatusForbidden, fmt.Errorf("refusing operation on unmanaged or non-internal network %q", netName)
	}
	return 0, nil
}

func (p *SocketProxy) inspectImageCreate(r *http.Request) ([]byte, int, error) {
	if r.Body != nil {
		var buf [1]byte
		n, err := r.Body.Read(buf[:])
		if n > 0 || (err != nil && err != io.EOF) {
			return nil, http.StatusForbidden, errors.New("POST /images/create with request body is forbidden")
		}
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, http.StatusForbidden, fmt.Errorf("invalid query string on POST /images/create: %w", err)
	}
	for k, vals := range q {
		if len(vals) > 1 {
			return nil, http.StatusForbidden, fmt.Errorf("duplicate query parameter %q is forbidden on POST /images/create", k)
		}
		switch k {
		case "fromImage", "tag", "platform":
		default:
			return nil, http.StatusForbidden, fmt.Errorf("query parameter %q is forbidden on POST /images/create", k)
		}
	}
	fromImage := strings.TrimSpace(q.Get("fromImage"))
	if fromImage == "" || strings.Contains(fromImage, "..") || strings.Contains(fromImage, "://") || hasControlOrSpace(fromImage) {
		return nil, http.StatusForbidden, fmt.Errorf("invalid fromImage %q on POST /images/create", fromImage)
	}
	if tag := strings.TrimSpace(q.Get("tag")); tag != "" {
		if strings.Contains(tag, "/") || strings.Contains(tag, "..") || hasControlOrSpace(tag) {
			return nil, http.StatusForbidden, fmt.Errorf("invalid tag %q on POST /images/create", tag)
		}
	}
	if platform := strings.TrimSpace(q.Get("platform")); platform != "" {
		if strings.Contains(platform, "..") || hasControlOrSpace(platform) {
			return nil, http.StatusForbidden, fmt.Errorf("invalid platform %q on POST /images/create", platform)
		}
	}
	return nil, 0, nil
}

func (p *SocketProxy) readJSONBody(r *http.Request, dst any) ([]byte, error) {
	if r.Body == nil {
		return nil, errors.New("empty request payload")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, p.maxBodyBytes+1))
	if err != nil || int64(len(body)) > p.maxBodyBytes {
		return nil, errors.New("invalid or oversized request payload")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(dst); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		return nil, errors.New("malformed JSON payload")
	}
	return body, nil
}

func (p *SocketProxy) inspectContainerCreate(r *http.Request) ([]byte, int, error) {
	var payload struct {
		Image      string            `json:"Image"`
		User       string            `json:"User"`
		Labels     map[string]string `json:"Labels"`
		HostConfig *struct {
			Privileged                                                       bool `json:"Privileged"`
			ReadonlyRootfs                                                   bool `json:"ReadonlyRootfs"`
			CapDrop, CapAdd, SecurityOpt, Binds, VolumesFrom                 []string
			MaskedPaths, ReadonlyPaths                                       []string
			Sysctls                                                          map[string]string
			PortBindings                                                     map[string][]struct{ HostIp string }
			Devices, DeviceRequests                                          []json.RawMessage
			NetworkMode, PidMode, IpcMode, UTSMode, UsernsMode, CgroupnsMode string
			Mounts                                                           []struct {
				Type, Source, Target string
				VolumeOptions        *struct {
					DriverConfig json.RawMessage `json:"DriverConfig"`
				} `json:"VolumeOptions"`
			}
		} `json:"HostConfig"`
		NetworkingConfig *struct {
			EndpointsConfig map[string]struct {
				NetworkID string `json:"NetworkID"`
			} `json:"EndpointsConfig"`
		} `json:"NetworkingConfig"`
	}
	body, err := p.readJSONBody(r, &payload)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	if strings.TrimSpace(payload.Image) == "" {
		return nil, http.StatusBadRequest, errors.New("unrecognized container create payload: missing Image")
	}
	if payload.Labels[LabelManaged] != "true" {
		return nil, http.StatusForbidden, errors.New("container must set acf.factory.managed=true label")
	}
	if !isExplicitNonRootUser(payload.User) {
		return nil, http.StatusForbidden, fmt.Errorf("container User %q must be explicit non-root", payload.User)
	}
	hc := payload.HostConfig
	if hc == nil || hc.Privileged || len(hc.CapAdd) > 0 || len(hc.Devices) > 0 || len(hc.DeviceRequests) > 0 || len(hc.VolumesFrom) > 0 {
		return nil, http.StatusForbidden, errors.New("privileged containers, CapAdd, Devices, VolumesFrom, and missing HostConfig are forbidden")
	}
	if !slices.ContainsFunc(hc.CapDrop, func(c string) bool { return strings.EqualFold(strings.TrimSpace(c), "ALL") }) {
		return nil, http.StatusForbidden, errors.New("CapDrop must include ALL")
	}
	kind := payload.Labels[LabelKind]
	netMode := strings.TrimSpace(hc.NetworkMode)
	allowWritableRoot := (kind == KindService || kind == KindCompose) && strings.HasPrefix(netMode, "acf-svc-net-") && isAllowedManagedNetworkName(netMode)
	if !hc.ReadonlyRootfs && !allowWritableRoot {
		return nil, http.StatusForbidden, errors.New("ReadonlyRootfs must be true")
	}
	if payload.NetworkingConfig != nil {
		for epNet, epCfg := range payload.NetworkingConfig.EndpointsConfig {
			if !isAllowedManagedNetworkName(epNet) {
				return nil, http.StatusForbidden, fmt.Errorf("network endpoint %q is not an allowed managed network", epNet)
			}
			if strings.TrimSpace(epCfg.NetworkID) != "" {
				return nil, http.StatusForbidden, fmt.Errorf("network endpoint %q must not specify NetworkID", epNet)
			}
			if !hc.ReadonlyRootfs && epNet != netMode {
				return nil, http.StatusForbidden, fmt.Errorf("writable-root container network endpoint %q must match NetworkMode %q", epNet, netMode)
			}
		}
	}
	if len(hc.MaskedPaths) > 0 || len(hc.ReadonlyPaths) > 0 || len(hc.Sysctls) > 0 {
		return nil, http.StatusForbidden, errors.New("custom MaskedPaths, ReadonlyPaths, and Sysctls are forbidden")
	}
	for portKey, bindings := range hc.PortBindings {
		for _, b := range bindings {
			ipStr := strings.TrimSpace(b.HostIp)
			addr, err := netip.ParseAddr(ipStr)
			if err != nil || addr.Zone() != "" || !addr.IsLoopback() {
				return nil, http.StatusForbidden, fmt.Errorf("port binding %s HostIp %q must be loopback (127.0.0.1 or ::1)", portKey, b.HostIp)
			}
		}
	}
	hasNNP := false
	for _, rawOpt := range hc.SecurityOpt {
		opt := strings.ToLower(strings.TrimSpace(rawOpt))
		switch opt {
		case "":
			continue
		case "no-new-privileges", "no-new-privileges:true", "no-new-privileges=true":
			hasNNP = true
		default:
			return nil, http.StatusForbidden, fmt.Errorf("forbidden SecurityOpt %q", rawOpt)
		}
	}
	if !hasNNP {
		return nil, http.StatusForbidden, errors.New("SecurityOpt must include no-new-privileges:true")
	}
	for _, m := range []string{hc.PidMode, hc.NetworkMode, hc.IpcMode, hc.UTSMode, hc.UsernsMode, hc.CgroupnsMode} {
		if strings.EqualFold(strings.TrimSpace(m), "host") {
			return nil, http.StatusForbidden, errors.New("host namespace mode is forbidden")
		}
	}
	for _, m := range []string{hc.PidMode, hc.NetworkMode, hc.IpcMode} {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(m)), "container:") {
			return nil, http.StatusForbidden, errors.New("container namespace sharing is forbidden")
		}
	}
	for _, b := range hc.Binds {
		parts := strings.Split(b, ":")
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return nil, http.StatusForbidden, fmt.Errorf("invalid bind mount specification %q", b)
		}
		src, target := parts[0], parts[1]
		if !(containerNameRe.MatchString(src) && !strings.Contains(src, "..")) &&
			!isWithinAllowedRoots(src, p.allowedRoots) &&
			!isAllowedBrokerSocketMount(src, target, p.brokerSocketDir) {
			return nil, http.StatusForbidden, fmt.Errorf("host bind mount %q is outside allowed client roots", src)
		}
	}
	for _, m := range hc.Mounts {
		switch strings.ToLower(strings.TrimSpace(m.Type)) {
		case "bind":
			if !isWithinAllowedRoots(m.Source, p.allowedRoots) &&
				!isAllowedBrokerSocketMount(m.Source, m.Target, p.brokerSocketDir) {
				return nil, http.StatusForbidden, fmt.Errorf("host bind mount %q is outside allowed client roots", m.Source)
			}
		case "volume":
			if m.VolumeOptions != nil {
				if dc := bytes.TrimSpace(m.VolumeOptions.DriverConfig); len(dc) > 0 && !bytes.Equal(dc, []byte("null")) {
					return nil, http.StatusForbidden, errors.New("volume DriverConfig is forbidden")
				}
			}
			if src := strings.TrimSpace(m.Source); src != "" && (!containerNameRe.MatchString(src) || strings.Contains(src, "..")) {
				return nil, http.StatusForbidden, fmt.Errorf("invalid volume name %q", m.Source)
			}
		case "tmpfs":
		default:
			return nil, http.StatusForbidden, fmt.Errorf("unrecognized mount type %q", m.Type)
		}
	}
	return body, 0, nil
}

func (p *SocketProxy) inspectContainerExec(r *http.Request) ([]byte, int, error) {
	var payload struct {
		Privileged bool   `json:"Privileged"`
		User       string `json:"User"`
	}
	body, err := p.readJSONBody(r, &payload)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	if payload.Privileged {
		return nil, http.StatusForbidden, errors.New("privileged exec is forbidden")
	}
	if !isExplicitNonRootUser(payload.User) {
		return nil, http.StatusForbidden, fmt.Errorf("exec User %q must be explicit non-root", payload.User)
	}
	return body, 0, nil
}

func (p *SocketProxy) inspectVolumeCreate(r *http.Request) ([]byte, int, error) {
	var payload struct {
		Driver     string            `json:"Driver"`
		DriverOpts map[string]string `json:"DriverOpts"`
		Labels     map[string]string `json:"Labels"`
	}
	body, err := p.readJSONBody(r, &payload)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	if payload.Labels[LabelManaged] != "true" {
		return nil, http.StatusForbidden, errors.New("volume must set acf.factory.managed=true label")
	}
	if len(payload.DriverOpts) > 0 {
		return nil, http.StatusForbidden, errors.New("volume DriverOpts are forbidden")
	}
	if drv := strings.TrimSpace(payload.Driver); drv != "" && drv != "local" {
		return nil, http.StatusForbidden, fmt.Errorf("volume Driver %q is forbidden", drv)
	}
	return body, 0, nil
}

func (p *SocketProxy) inspectNetworkCreate(r *http.Request) ([]byte, int, error) {
	var payload struct {
		Name       string            `json:"Name"`
		Driver     string            `json:"Driver"`
		Internal   bool              `json:"Internal"`
		EnableIPv6 bool              `json:"EnableIPv6"`
		Labels     map[string]string `json:"Labels"`
	}
	body, err := p.readJSONBody(r, &payload)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	if !isAllowedManagedNetworkName(payload.Name) {
		return nil, http.StatusForbidden, fmt.Errorf("network name %q must start with acf-net- or acf-svc-net-", payload.Name)
	}
	if payload.Labels[LabelManaged] != "true" || !payload.Internal || payload.EnableIPv6 {
		return nil, http.StatusForbidden, errors.New("network must be managed, internal=true, and EnableIPv6=false")
	}
	if drv := strings.TrimSpace(payload.Driver); drv != "" && drv != "bridge" {
		return nil, http.StatusForbidden, fmt.Errorf("network driver %q is forbidden", drv)
	}
	return body, 0, nil
}

func (p *SocketProxy) inspectNetworkConnectDisconnect(r *http.Request, name, action string) ([]byte, int, error) {
	if st, err := p.verifyNetworkManaged(r.Context(), name, false); err != nil {
		return nil, st, err
	}
	var payload struct {
		Container string `json:"Container"`
	}
	body, err := p.readJSONBody(r, &payload)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	if strings.TrimSpace(payload.Container) == "" {
		return nil, http.StatusBadRequest, errors.New("missing Container in network connect/disconnect request")
	}
	if st, err := p.verifyContainerPolicy(r.Context(), payload.Container, false, action != "disconnect"); err != nil {
		return nil, st, err
	}
	return body, 0, nil
}

func isExplicitNonRootUser(raw string) bool {
	u := strings.TrimSpace(raw)
	if u == "" || hasControlOrSpace(u) {
		return false
	}
	if strings.EqualFold(u, "root") || u == "0" {
		return false
	}
	if userPart, groupPart, hasGroup := strings.Cut(u, ":"); hasGroup {
		if userPart == "" || groupPart == "" || strings.EqualFold(userPart, "root") || strings.EqualFold(groupPart, "root") {
			return false
		}
		if strings.TrimLeft(userPart, "0") == "" || strings.TrimLeft(groupPart, "0") == "" {
			return false
		}
		return true
	}
	if strings.TrimLeft(u, "0") == "" {
		return false
	}
	return true
}

func stripAPIVersion(rawPath string) string {
	p := path.Clean(rawPath)
	if loc := apiVersionPrefixRe.FindStringIndex(p); loc != nil {
		return p[loc[1]-1:]
	}
	return p
}

func matchContainerPath(stripped string) (string, bool) {
	id, ok := strings.CutPrefix(stripped, "/containers/")
	return id, ok && id != "" && id != "create" && id != "json" && !strings.Contains(id, "/")
}

func matchContainerJSONPath(stripped string) (string, bool) {
	rest, ok := strings.CutPrefix(stripped, "/containers/")
	id, ok2 := strings.CutSuffix(rest, "/json")
	return id, ok && ok2 && id != "" && !strings.Contains(id, "/")
}

func matchContainerExecPath(stripped string) (string, bool) {
	rest, ok := strings.CutPrefix(stripped, "/containers/")
	id, ok2 := strings.CutSuffix(rest, "/exec")
	return id, ok && ok2 && id != "" && !strings.Contains(id, "/")
}

func matchContainerActionPath(stripped string) (string, bool) {
	rest, ok := strings.CutPrefix(stripped, "/containers/")
	if !ok {
		return "", false
	}
	id, action, found := strings.Cut(rest, "/")
	if !found || id == "" || strings.Contains(action, "/") {
		return "", false
	}
	switch action {
	case "start", "stop", "restart", "wait", "attach", "resize":
		return id, true
	}
	return "", false
}

func matchExecJSONPath(stripped string) (string, bool) {
	rest, ok := strings.CutPrefix(stripped, "/exec/")
	id, ok2 := strings.CutSuffix(rest, "/json")
	return id, ok && ok2 && id != "" && !strings.Contains(id, "/")
}

func matchExecStartPath(stripped string) (string, bool) {
	rest, ok := strings.CutPrefix(stripped, "/exec/")
	id, ok2 := strings.CutSuffix(rest, "/start")
	return id, ok && ok2 && id != "" && !strings.Contains(id, "/")
}

func matchImageJSONPath(stripped string) (string, bool) {
	rest, ok := strings.CutPrefix(stripped, "/images/")
	name, ok2 := strings.CutSuffix(rest, "/json")
	if !ok || !ok2 || name == "" {
		return "", false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") || hasControlOrSpace(seg) {
			return "", false
		}
	}
	return name, true
}

func matchVolumePath(stripped string) (string, bool) {
	name, ok := strings.CutPrefix(stripped, "/volumes/")
	return name, ok && name != "" && name != "create" && !strings.Contains(name, "/")
}

func matchNetworkPath(stripped string) (string, bool) {
	name, ok := strings.CutPrefix(stripped, "/networks/")
	return name, ok && name != "" && name != "create" && !strings.Contains(name, "/")
}

func matchNetworkActionPath(stripped string) (string, string, bool) {
	rest, ok := strings.CutPrefix(stripped, "/networks/")
	if !ok {
		return "", "", false
	}
	name, action, found := strings.Cut(rest, "/")
	if !found || name == "" || strings.Contains(action, "/") {
		return "", "", false
	}
	if action == "connect" || action == "disconnect" {
		return name, action, true
	}
	return "", "", false
}

func canonicalizePathPrefix(absPath string) (string, error) {
	clean := filepath.Clean(absPath)
	cur := clean
	var tail []string
	for {
		fi, lerr := os.Lstat(cur)
		if lerr == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", fmt.Errorf("resolve symlink %q: %w", cur, err)
			}
			_ = fi
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(lerr, os.ErrNotExist) {
			return "", lerr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isWithinAllowedRoots(src string, roots []string) bool {
	if strings.ContainsRune(src, '\x00') || !filepath.IsAbs(src) || len(roots) == 0 {
		return false
	}
	clean := filepath.Clean(src)
	if _, lerr := os.Lstat(clean); lerr == nil {
		if resolved, err := filepath.EvalSymlinks(clean); err != nil {
			return false
		} else {
			clean = filepath.Clean(resolved)
		}
	} else {
		canon, err := canonicalizePathPrefix(clean)
		if err != nil {
			return false
		}
		clean = canon
	}
	return slices.ContainsFunc(roots, func(root string) bool { return clean == root || strings.HasPrefix(clean, root+"/") })
}

func isAllowedBrokerSocketMount(src, target, brokerDir string) bool {
	if brokerDir == "" || target != brokerSocketMountTarget {
		return false
	}
	if strings.ContainsRune(src, '\x00') || !filepath.IsAbs(src) {
		return false
	}
	clean := filepath.Clean(src)
	if !brokerSocketFileRe.MatchString(filepath.Base(clean)) {
		return false
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(clean))
	if err != nil || filepath.Clean(dir) != brokerDir {
		return false
	}
	fi, err := os.Lstat(filepath.Join(dir, filepath.Base(clean)))
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.Mode()&os.ModeSocket == 0 {
		return false
	}
	return true
}

func writeDockerError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}
