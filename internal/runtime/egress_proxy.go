package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	KindEgressProxy          = "egress-proxy"
	EgressProxyContainerName = "acf-factory-egress"

	egressProxyUser        = "65532:65532"
	egressProxyTmpfsPath   = "/run/egress"
	egressProxyTmpfsOpts   = "rw,nosuid,nodev,noexec,mode=0700,size=4m,uid=65532,gid=65532"
	egressProxyMemoryBytes = int64(128 * 1024 * 1024)
	egressProxyPidsLimit   = int64(128)
	maxExecOutputBytes     = 2 << 20
)

var (
	ErrEgressProxyUnhealthy = errors.New("shared egress proxy unavailable or unhealthy")
	containerNameRe         = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	containerIDRe           = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
)

// EgressProxySpec configures the shared hardened egress proxy container.
type EgressProxySpec struct {
	Image         string
	ContainerName string
}

// EgressClientEndpoint mirrors the JSON returned by `/factory-egress ctl set-client`.
type EgressClientEndpoint struct {
	ClientID   string   `json:"client_id"`
	ListenAddr string   `json:"listen_addr"`
	Allowlist  []string `json:"allowlist"`
}

// EgressBlockedEvent mirrors the JSON returned by `/factory-egress ctl events`.
type EgressBlockedEvent struct {
	Timestamp time.Time `json:"timestamp"`
	ClientID  string    `json:"client_id"`
	Target    string    `json:"target"`
	Reason    string    `json:"reason"`
}

// ExecResult captures stdout, stderr, and exit status from Docker Engine Exec API.
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

type containerInspectObj struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	Image string `json:"Image"`
	State struct {
		Status   string `json:"Status"`
		Running  bool   `json:"Running"`
		ExitCode int    `json:"ExitCode"`
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		User   string            `json:"User"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		Privileged     bool              `json:"Privileged"`
		ReadonlyRootfs bool              `json:"ReadonlyRootfs"`
		CapDrop        []string          `json:"CapDrop"`
		CapAdd         []string          `json:"CapAdd"`
		SecurityOpt    []string          `json:"SecurityOpt"`
		Tmpfs          map[string]string `json:"Tmpfs"`
		Memory         int64             `json:"Memory"`
		MemorySwap     int64             `json:"MemorySwap"`
		NanoCpus       int64             `json:"NanoCpus"`
		PidsLimit      *int64            `json:"PidsLimit"`
		NetworkMode    string            `json:"NetworkMode"`
		PidMode        string            `json:"PidMode"`
		IpcMode        string            `json:"IpcMode"`
		UTSMode        string            `json:"UTSMode"`
		UsernsMode     string            `json:"UsernsMode"`
		Mounts         []mountSpec       `json:"Mounts"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]struct {
			NetworkID string `json:"NetworkID"`
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

// EnsureEgressProxy idempotently creates, starts, and health-checks the hardened shared egress proxy container.
func (c *EngineClient) EnsureEgressProxy(ctx context.Context, spec EgressProxySpec) (string, error) {
	if err := c.checkReady(); err != nil {
		return "", err
	}
	name, err := validateEgressProxyName(spec.ContainerName)
	if err != nil {
		return "", err
	}
	img := strings.TrimSpace(spec.Image)
	if img == "" || hasControlOrSpace(img) {
		return "", fmt.Errorf("%w: invalid egress proxy image %q", ErrInvalidResourceSpec, spec.Image)
	}

	cur, found, err := c.inspectContainer(ctx, name)
	if err != nil {
		return "", err
	}
	if found {
		if err := verifyEgressProxyContainer(name, cur); err != nil {
			return "", err
		}
		if cur.Config.Image != img {
			return "", fmt.Errorf("%w: egress proxy container %q uses image %q, want %q", ErrResourceDrift, name, cur.Config.Image, img)
		}
		if !cur.State.Running {
			if err := c.startContainer(ctx, cur.ID); err != nil {
				return "", fmt.Errorf("%w: start existing egress proxy %q: %v", ErrEgressProxyUnhealthy, name, err)
			}
		}
		if err := c.waitEgressProxyHealthy(ctx, cur.ID); err != nil {
			return "", err
		}
		return cur.ID, nil
	}

	pids := egressProxyPidsLimit
	createReq := map[string]any{
		"Image": img,
		"User":  egressProxyUser,
		"Env":   []string{"ACF_EGRESS_HOST_TARGET=host.docker.internal"},
		"Labels": map[string]string{
			LabelManaged: "true",
			LabelKind:    KindEgressProxy,
		},
		"HostConfig": map[string]any{
			"Privileged":     false,
			"CapDrop":        []string{"ALL"},
			"SecurityOpt":    []string{"no-new-privileges:true"},
			"ReadonlyRootfs": true,
			"ExtraHosts":     []string{"host.docker.internal:host-gateway"},
			"Tmpfs": map[string]string{
				egressProxyTmpfsPath: egressProxyTmpfsOpts,
			},
			"Memory":     egressProxyMemoryBytes,
			"MemorySwap": egressProxyMemoryBytes,
			"PidsLimit":  &pids,
		},
	}
	var created struct {
		ID string `json:"Id"`
	}
	code, err := c.doJSON(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), createReq, &created)
	if err != nil {
		return "", err
	}
	if (code != http.StatusCreated && code != http.StatusOK) || created.ID == "" {
		return "", fmt.Errorf("create egress proxy %q: unexpected HTTP %d id=%q", name, code, created.ID)
	}
	if err := c.startContainer(ctx, created.ID); err != nil {
		_ = c.forceRemoveContainer(context.Background(), created.ID)
		return "", fmt.Errorf("%w: start egress proxy %q: %v", ErrEgressProxyUnhealthy, name, err)
	}
	if err := c.waitEgressProxyHealthy(ctx, created.ID); err != nil {
		_ = c.forceRemoveContainer(context.Background(), created.ID)
		return "", err
	}
	return created.ID, nil
}

// ConfigureEgressClient attaches the shared egress proxy to the client's internal network
// and configures a dedicated listener bound to the proxy's explicit non-wildcard IPv4 on that network.
func (c *EngineClient) ConfigureEgressClient(ctx context.Context, proxyName, clientID, networkName string, allowlist []string) (EgressClientEndpoint, error) {
	return c.ConfigureEgressClientWithHostPorts(ctx, proxyName, clientID, networkName, allowlist, nil)
}

// ConfigureEgressClientWithHostPorts attaches the shared egress proxy to the client's internal network
// and configures a dedicated listener enforcing allowlist and optional allowlisted host_ports.
func (c *EngineClient) ConfigureEgressClientWithHostPorts(ctx context.Context, proxyName, clientID, networkName string, allowlist []string, hostPorts []int) (EgressClientEndpoint, error) {
	if err := c.checkReady(); err != nil {
		return EgressClientEndpoint{}, err
	}
	if !clientIDRe.MatchString(clientID) {
		return EgressClientEndpoint{}, fmt.Errorf("%w: invalid client id %q", ErrInvalidResourceSpec, clientID)
	}
	if len(allowlist) == 0 {
		return EgressClientEndpoint{}, fmt.Errorf("%w: allowlist cannot be empty", ErrInvalidResourceSpec)
	}
	for _, entry := range allowlist {
		if entry == "" || hasControlOrSpace(entry) || strings.Contains(entry, ",") {
			return EgressClientEndpoint{}, fmt.Errorf("%w: invalid allowlist entry %q", ErrInvalidResourceSpec, entry)
		}
	}
	var hostPortStrs []string
	for _, p := range hostPorts {
		if p < 1 || p > 65535 {
			return EgressClientEndpoint{}, fmt.Errorf("%w: invalid host port %d", ErrInvalidResourceSpec, p)
		}
		hostPortStrs = append(hostPortStrs, fmt.Sprintf("%d", p))
	}
	wantNet := "acf-net-" + clientID
	netName := cmp.Or(strings.TrimSpace(networkName), wantNet)
	if netName != wantNet {
		return EgressClientEndpoint{}, fmt.Errorf("%w: network %q does not match client %q (want %q)", ErrInvalidResourceSpec, netName, clientID, wantNet)
	}
	if err := c.verifyManagedClientNetwork(ctx, netName, clientID); err != nil {
		return EgressClientEndpoint{}, err
	}

	pName, err := validateEgressProxyName(proxyName)
	if err != nil {
		return EgressClientEndpoint{}, err
	}
	cur, found, err := c.inspectContainer(ctx, pName)
	if err != nil {
		return EgressClientEndpoint{}, err
	}
	if !found {
		return EgressClientEndpoint{}, fmt.Errorf("%w: container %q not found", ErrEgressProxyUnhealthy, pName)
	}
	if err := verifyEgressProxyContainer(pName, cur); err != nil {
		return EgressClientEndpoint{}, err
	}
	if !cur.State.Running {
		return EgressClientEndpoint{}, fmt.Errorf("%w: container %q is not running", ErrEgressProxyUnhealthy, pName)
	}

	proxyIP := cur.NetworkSettings.Networks[netName].IPAddress
	if !isValidBindIPv4(proxyIP) {
		code, err := c.doJSON(ctx, http.MethodPost, "/networks/"+url.PathEscape(netName)+"/connect", map[string]string{"Container": cur.ID}, nil)
		if err != nil && code != http.StatusForbidden && code != http.StatusConflict {
			return EgressClientEndpoint{}, fmt.Errorf("connect egress proxy %q to %q: %w", pName, netName, err)
		}
		cur, found, err = c.inspectContainer(ctx, cur.ID)
		if err != nil {
			return EgressClientEndpoint{}, err
		}
		if !found || !cur.State.Running {
			return EgressClientEndpoint{}, fmt.Errorf("%w: container %q vanished after network connect", ErrEgressProxyUnhealthy, pName)
		}
		proxyIP = cur.NetworkSettings.Networks[netName].IPAddress
	}
	if !isValidBindIPv4(proxyIP) {
		return EgressClientEndpoint{}, fmt.Errorf("%w: egress proxy %q has no valid IPv4 on %q (got %q)", ErrEgressProxyUnhealthy, pName, netName, proxyIP)
	}

	listenAddr := net.JoinHostPort(proxyIP, "0")
	cmd := []string{"/factory-egress", "ctl", "set-client"}
	if len(hostPortStrs) > 0 {
		cmd = append(cmd, "-host-ports", strings.Join(hostPortStrs, ","))
	}
	cmd = append(cmd, clientID, strings.Join(allowlist, ","), listenAddr)
	res, err := c.ExecContainer(ctx, cur.ID, cmd)
	if err != nil {
		return EgressClientEndpoint{}, fmt.Errorf("%w: ctl set-client %q: %v", ErrEgressProxyUnhealthy, clientID, err)
	}
	if res.ExitCode != 0 {
		return EgressClientEndpoint{}, fmt.Errorf("%w: ctl set-client %q failed (exit %d): %s", ErrEgressProxyUnhealthy, clientID, res.ExitCode, strings.TrimSpace(cmp.Or(res.Stderr, res.Stdout)))
	}
	var ep EgressClientEndpoint
	if err := json.Unmarshal([]byte(res.Stdout), &ep); err != nil {
		return EgressClientEndpoint{}, fmt.Errorf("%w: decode set-client response: %v", ErrEgressProxyUnhealthy, err)
	}
	host, port, splitErr := net.SplitHostPort(ep.ListenAddr)
	if ep.ClientID != clientID || splitErr != nil || host != proxyIP || port == "" || port == "0" {
		return EgressClientEndpoint{}, fmt.Errorf("%w: invalid client endpoint returned: %+v", ErrEgressProxyUnhealthy, ep)
	}
	return ep, nil
}

// RemoveEgressClient removes a client's listener from the proxy and disconnects its internal network.
func (c *EngineClient) RemoveEgressClient(ctx context.Context, proxyName, clientID, networkName string) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	if !clientIDRe.MatchString(clientID) {
		return fmt.Errorf("%w: invalid client id %q", ErrInvalidResourceSpec, clientID)
	}
	wantNet := "acf-net-" + clientID
	netName := cmp.Or(strings.TrimSpace(networkName), wantNet)
	if netName != wantNet {
		return fmt.Errorf("%w: network %q does not match client %q (want %q)", ErrInvalidResourceSpec, netName, clientID, wantNet)
	}
	pName, err := validateEgressProxyName(proxyName)
	if err != nil {
		return err
	}
	cur, found, err := c.inspectContainer(ctx, pName)
	if err != nil || !found {
		return err
	}
	if err := verifyEgressProxyContainer(pName, cur); err != nil {
		return err
	}
	if cur.State.Running {
		res, err := c.ExecContainer(ctx, cur.ID, []string{"/factory-egress", "ctl", "remove-client", clientID})
		if err != nil {
			return err
		}
		if res.ExitCode != 0 && !strings.Contains(strings.ToLower(res.Stderr+res.Stdout), "not found") && !strings.Contains(res.Stderr+res.Stdout, "404") {
			return fmt.Errorf("ctl remove-client %q failed (exit %d): %s", clientID, res.ExitCode, strings.TrimSpace(cmp.Or(res.Stderr, res.Stdout)))
		}
	}
	code, err := c.doJSON(ctx, http.MethodPost, "/networks/"+url.PathEscape(netName)+"/disconnect", map[string]any{"Container": cur.ID, "Force": true}, nil)
	if err != nil && code != http.StatusNotFound && !strings.Contains(strings.ToLower(err.Error()), "not connected") {
		return err
	}
	return nil
}

// EgressBlockedEvents queries recent blocked egress attempts from the shared proxy container.
func (c *EngineClient) EgressBlockedEvents(ctx context.Context, proxyName, clientID string) ([]EgressBlockedEvent, error) {
	if err := c.checkReady(); err != nil {
		return nil, err
	}
	if clientID != "" && !clientIDRe.MatchString(clientID) {
		return nil, fmt.Errorf("%w: invalid client id %q", ErrInvalidResourceSpec, clientID)
	}
	pName, err := validateEgressProxyName(proxyName)
	if err != nil {
		return nil, err
	}
	cur, found, err := c.inspectContainer(ctx, pName)
	if err != nil {
		return nil, err
	}
	if !found || !cur.State.Running {
		return nil, fmt.Errorf("%w: container %q not running", ErrEgressProxyUnhealthy, pName)
	}
	if err := verifyEgressProxyContainer(pName, cur); err != nil {
		return nil, err
	}
	cmd := []string{"/factory-egress", "ctl", "events"}
	if clientID != "" {
		cmd = append(cmd, clientID)
	}
	res, err := c.ExecContainer(ctx, cur.ID, cmd)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("ctl events failed (exit %d): %s", res.ExitCode, strings.TrimSpace(cmp.Or(res.Stderr, res.Stdout)))
	}
	var events []EgressBlockedEvent
	if err := json.Unmarshal([]byte(res.Stdout), &events); err != nil {
		return nil, fmt.Errorf("decode ctl events: %w", err)
	}
	return events, nil
}

// StopEgressProxy stops and removes the factory-managed shared egress proxy container.
func (c *EngineClient) StopEgressProxy(ctx context.Context, proxyName string) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	pName, err := validateEgressProxyName(proxyName)
	if err != nil {
		return err
	}
	cur, found, err := c.inspectContainer(ctx, pName)
	if err != nil || !found {
		return err
	}
	if cur.Config.Labels[LabelManaged] != "true" || cur.Config.Labels[LabelKind] != KindEgressProxy {
		return fmt.Errorf("%w: refusing to stop unmanaged or non-egress container %q", ErrResourceDrift, pName)
	}
	if cur.State.Running {
		_ = c.stopContainer(ctx, cur.ID)
	}
	return c.forceRemoveContainer(ctx, cur.ID)
}

// ExecContainer runs a non-interactive command inside a factory-managed container via Docker Engine Exec API.
func (c *EngineClient) ExecContainer(ctx context.Context, containerID string, cmd []string) (ExecResult, error) {
	if err := c.checkReady(); err != nil {
		return ExecResult{}, err
	}
	if !containerIDRe.MatchString(containerID) || strings.Contains(containerID, "..") || len(cmd) == 0 {
		return ExecResult{}, fmt.Errorf("%w: invalid exec target or empty command", ErrInvalidResourceSpec)
	}
	cur, found, err := c.inspectContainer(ctx, containerID)
	if err != nil {
		return ExecResult{}, err
	}
	if !found {
		return ExecResult{}, fmt.Errorf("%w: container %q not found", ErrEngineUnavailable, containerID)
	}
	if cur.Config.Labels[LabelManaged] != "true" {
		return ExecResult{}, fmt.Errorf("%w: refusing to exec in unmanaged container %q", ErrResourceDrift, containerID)
	}

	execUser := strings.TrimSpace(cur.Config.User)
	if !isExplicitNonRootUser(execUser) {
		switch cur.Config.Labels[LabelKind] {
		case KindEgressProxy:
			execUser = egressProxyUser
		case KindService:
			execUser = cmp.Or(defaultServiceUserPostgres, defaultSessionUser)
		default:
			execUser = defaultSessionUser
		}
	}
	var execCreated struct {
		ID string `json:"Id"`
	}
	code, err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(cur.ID)+"/exec", map[string]any{
		"AttachStdout": true,
		"AttachStderr": true,
		"Tty":          false,
		"User":         execUser,
		"Cmd":          cmd,
	}, &execCreated)
	if err != nil {
		return ExecResult{}, err
	}
	if (code != http.StatusCreated && code != http.StatusOK) || execCreated.ID == "" {
		return ExecResult{}, fmt.Errorf("create exec in %q: HTTP %d id=%q", containerID, code, execCreated.ID)
	}

	raw, err := c.startExecRaw(ctx, execCreated.ID)
	if err != nil {
		return ExecResult{}, err
	}
	stdout, stderr, err := demuxDockerStream(raw)
	if err != nil {
		return ExecResult{}, fmt.Errorf("demux exec output: %w", err)
	}
	var inspect struct {
		Running  bool `json:"Running"`
		ExitCode int  `json:"ExitCode"`
	}
	for i := 0; i < 20; i++ {
		code, err = c.doJSON(ctx, http.MethodGet, "/exec/"+url.PathEscape(execCreated.ID)+"/json", nil, &inspect)
		if err != nil {
			return ExecResult{}, err
		}
		if code != http.StatusOK {
			return ExecResult{}, fmt.Errorf("inspect exec %q: HTTP %d", execCreated.ID, code)
		}
		if !inspect.Running {
			break
		}
		select {
		case <-ctx.Done():
			return ExecResult{}, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	if inspect.Running {
		return ExecResult{}, fmt.Errorf("exec %q in %q did not finish in time", execCreated.ID, containerID)
	}
	return ExecResult{Stdout: string(stdout), Stderr: string(stderr), ExitCode: inspect.ExitCode}, nil
}

func (c *EngineClient) startExecRaw(ctx context.Context, execID string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker/exec/"+url.PathEscape(execID)+"/start", strings.NewReader(`{"Detach":false,"Tty":false}`))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	execHTTP := &http.Client{Transport: c.http.Transport}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		execHTTP.Timeout = 30 * time.Second
	}
	resp, err := execHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: POST /exec/%s/start: %w", ErrEngineUnavailable, execID, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxExecOutputBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("docker API POST /exec/%s/start: HTTP %d (%s)", execID, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func demuxDockerStream(raw []byte) (stdout, stderr []byte, err error) {
	if len(raw) == 0 {
		return nil, nil, nil
	}
	var outBuf, errBuf bytes.Buffer
	for off := 0; off < len(raw); {
		if len(raw)-off < 8 {
			return nil, nil, errors.New("truncated docker stream frame header")
		}
		streamType := raw[off]
		if raw[off+1] != 0 || raw[off+2] != 0 || raw[off+3] != 0 || streamType > 2 {
			return nil, nil, fmt.Errorf("invalid docker stream frame header: %x", raw[off:off+8])
		}
		n := int(binary.BigEndian.Uint32(raw[off+4 : off+8]))
		off += 8
		if n < 0 || len(raw)-off < n {
			return nil, nil, errors.New("truncated docker stream frame payload")
		}
		switch streamType {
		case 1:
			outBuf.Write(raw[off : off+n])
		case 2:
			errBuf.Write(raw[off : off+n])
		}
		off += n
	}
	return outBuf.Bytes(), errBuf.Bytes(), nil
}

func (c *EngineClient) waitEgressProxyHealthy(ctx context.Context, containerID string) error {
	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		res, err := c.ExecContainer(ctx, containerID, []string{"/factory-egress", "ctl", "health"})
		if err == nil && res.ExitCode == 0 {
			var h struct {
				OK bool `json:"ok"`
			}
			if json.Unmarshal([]byte(res.Stdout), &h) == nil && h.OK {
				return nil
			}
			lastErr = fmt.Errorf("unexpected health payload %q", strings.TrimSpace(res.Stdout))
		} else if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(cmp.Or(res.Stderr, res.Stdout)))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %v", ErrEgressProxyUnhealthy, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("%w: health check timed out: %v", ErrEgressProxyUnhealthy, lastErr)
}

func validateEgressProxyName(proxyName string) (string, error) {
	pName := cmp.Or(strings.TrimSpace(proxyName), EgressProxyContainerName)
	if !containerNameRe.MatchString(pName) || strings.Contains(pName, "..") {
		return "", fmt.Errorf("%w: invalid egress proxy container name %q", ErrInvalidResourceSpec, pName)
	}
	return pName, nil
}

func verifyEgressProxyContainer(name string, cur containerInspectObj) error {
	if cur.Config.Labels[LabelManaged] != "true" || cur.Config.Labels[LabelKind] != KindEgressProxy {
		return fmt.Errorf("%w: egress proxy container %q is unmanaged or wrong kind (managed=%q kind=%q)",
			ErrResourceDrift, name, cur.Config.Labels[LabelManaged], cur.Config.Labels[LabelKind])
	}
	if cur.HostConfig.Privileged || !cur.HostConfig.ReadonlyRootfs || !slices.Contains(cur.HostConfig.CapDrop, "ALL") || len(cur.HostConfig.CapAdd) > 0 {
		return fmt.Errorf("%w: egress proxy container %q failed hardening check", ErrResourceDrift, name)
	}
	if cur.HostConfig.NetworkMode == "host" || cur.HostConfig.PidMode == "host" || cur.HostConfig.IpcMode == "host" || cur.HostConfig.UTSMode == "host" {
		return fmt.Errorf("%w: egress proxy container %q uses host namespace mode", ErrResourceDrift, name)
	}
	if cur.HostConfig.Memory <= 0 || cur.HostConfig.PidsLimit == nil || *cur.HostConfig.PidsLimit <= 0 {
		return fmt.Errorf("%w: egress proxy container %q missing memory or PIDs cap", ErrResourceDrift, name)
	}
	if !hasNoNewPrivileges(cur.HostConfig.SecurityOpt) || cur.Config.User != egressProxyUser {
		return fmt.Errorf("%w: egress proxy container %q missing no-new-privileges or non-root user %s", ErrResourceDrift, name, egressProxyUser)
	}
	tmpOpts := cur.HostConfig.Tmpfs[egressProxyTmpfsPath]
	if !hasAllTmpfsTokens(tmpOpts, "noexec", "nosuid", "nodev", "mode=0700", "uid=65532", "gid=65532") {
		return fmt.Errorf("%w: egress proxy container %q /run/egress tmpfs %q missing required hardening options", ErrResourceDrift, name, tmpOpts)
	}
	return nil
}

func hasAllTmpfsTokens(raw string, required ...string) bool {
	tokens := strings.Split(raw, ",")
	for i := range tokens {
		tokens[i] = strings.TrimSpace(tokens[i])
	}
	for _, req := range required {
		if !slices.Contains(tokens, req) {
			return false
		}
	}
	return true
}

func hasNoNewPrivileges(opts []string) bool {
	for _, o := range opts {
		if o == "no-new-privileges" || o == "no-new-privileges:true" || o == "no-new-privileges=true" {
			return true
		}
	}
	return false
}

func isValidBindIPv4(raw string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	return err == nil && addr.Is4() && addr.Zone() == "" && !addr.IsUnspecified()
}

func hasControlOrSpace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return true
		}
	}
	return false
}

func (c *EngineClient) inspectContainer(ctx context.Context, idOrName string) (containerInspectObj, bool, error) {
	var cur containerInspectObj
	code, err := c.doJSON(ctx, http.MethodGet, "/containers/"+url.PathEscape(idOrName)+"/json", nil, &cur)
	if err != nil {
		return containerInspectObj{}, false, err
	}
	if code == http.StatusNotFound {
		return containerInspectObj{}, false, nil
	}
	if code != http.StatusOK {
		return containerInspectObj{}, false, fmt.Errorf("inspect container %q: unexpected HTTP %d", idOrName, code)
	}
	return cur, true, nil
}

func (c *EngineClient) startContainer(ctx context.Context, id string) error {
	code, err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil)
	if err != nil {
		return err
	}
	if code != http.StatusNoContent && code != http.StatusNotModified && code != http.StatusOK {
		return fmt.Errorf("start container %q: unexpected HTTP %d", id, code)
	}
	return nil
}

func (c *EngineClient) stopContainer(ctx context.Context, id string) error {
	code, err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop?t=5", nil, nil)
	if err != nil {
		return err
	}
	if code != http.StatusNoContent && code != http.StatusNotModified && code != http.StatusNotFound && code != http.StatusOK {
		return fmt.Errorf("stop container %q: unexpected HTTP %d", id, code)
	}
	return nil
}

func (c *EngineClient) forceRemoveContainer(ctx context.Context, id string) error {
	code, err := c.doJSON(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id)+"?force=true&v=false", nil, nil)
	if err != nil {
		return err
	}
	if code != http.StatusNoContent && code != http.StatusOK && code != http.StatusNotFound {
		return fmt.Errorf("remove container %q: unexpected HTTP %d", id, code)
	}
	return nil
}
