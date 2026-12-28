package runtime

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	LabelSession = "acf.factory.session"
	LabelTicket  = "acf.factory.ticket"
	KindSession  = "session"

	defaultSessionHome = "/home/agent"
	defaultSessionUser = "1000:1000"
	sessionTmpfsOpts   = "rw,noexec,nosuid,nodev,size=64m"
)

var (
	ticketIDRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)
	envKeyRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// SessionLimits defines mandatory resource caps for a session container (ADR-001).
type SessionLimits struct {
	MemoryMB int
	CPUs     float64
	PIDs     int
}

// SessionContainerSpec defines the pure runtime inputs to start one hardened ephemeral session container.
type SessionContainerSpec struct {
	SessionID        string
	ClientID         string
	Harness          string
	TicketID         string
	Image            string
	ClientRoot       string
	WorkDir          string
	ReadOnlyWork     bool
	NetworkName      string
	LoginVolume      string
	CacheVolume      string
	Overlays         map[string]string // relative path under /work -> managed overlay volume name
	SessionHome      string
	User             string
	BrokerSocketPath string
	BrokerTCPPort    int
	BrokerToken      string
	Limits           SessionLimits
	Env              map[string]string
	Cmd              []string
	Tty              bool
	OpenStdin        bool
}

// SessionContainerInfo summarizes a running or stopped factory-managed session container.
type SessionContainerInfo struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	ClientID    string            `json:"client_id"`
	SessionID   string            `json:"session_id"`
	Harness     string            `json:"harness"`
	NetworkName string            `json:"network_name"`
	IPAddress   string            `json:"ip_address,omitempty"`
	Running     bool              `json:"running"`
	Status      string            `json:"status"`
	ExitCode    int               `json:"exit_code"`
	Labels      map[string]string `json:"labels,omitempty"`
}

// MemorySnapshot reports engine total memory and bytes reserved by running factory-managed containers.
type MemorySnapshot struct {
	TotalBytes     int64 `json:"total_bytes"`
	ReservedBytes  int64 `json:"reserved_bytes"`
	AvailableBytes int64 `json:"available_bytes"`
}

type mountSpec struct {
	Type     string `json:"Type"`
	Source   string `json:"Source"`
	Target   string `json:"Target"`
	ReadOnly bool   `json:"ReadOnly"`
}

// StartSessionContainer validates spec, verifies managed client resources, and creates + starts one hardened container.
func (c *EngineClient) StartSessionContainer(ctx context.Context, spec SessionContainerSpec) (SessionContainerInfo, error) {
	if err := c.checkReady(); err != nil {
		return SessionContainerInfo{}, err
	}
	norm, err := normalizeAndValidateSessionSpec(spec)
	if err != nil {
		return SessionContainerInfo{}, err
	}
	if err := c.verifyManagedClientNetwork(ctx, norm.NetworkName, norm.ClientID); err != nil {
		return SessionContainerInfo{}, err
	}
	if err := c.verifyManagedVolume(ctx, norm.LoginVolume, map[string]string{
		LabelManaged: "true", LabelKind: KindLogin, LabelHarness: norm.Harness,
	}, false); err != nil {
		return SessionContainerInfo{}, err
	}
	if err := c.verifyManagedVolume(ctx, norm.CacheVolume, map[string]string{
		LabelManaged: "true", LabelKind: KindCache, LabelClient: norm.ClientID,
	}, true); err != nil {
		return SessionContainerInfo{}, err
	}
	overlayRels := slices.Sorted(maps.Keys(norm.Overlays))
	for _, rel := range overlayRels {
		vol := norm.Overlays[rel]
		if err := c.verifyManagedVolume(ctx, vol, map[string]string{
			LabelManaged: "true", LabelKind: KindOverlay, LabelClient: norm.ClientID,
		}, true); err != nil {
			return SessionContainerInfo{}, err
		}
	}
	if len(overlayRels) > 0 && !norm.ReadOnlyWork {
		vols := make([]string, 0, len(overlayRels))
		for _, rel := range overlayRels {
			vols = append(vols, norm.Overlays[rel])
		}
		if err := c.initOverlayVolumes(ctx, norm.ClientID, norm.Image, norm.User, norm.SessionHome, vols); err != nil {
			return SessionContainerInfo{}, err
		}
	}

	loginTarget := path.Join(norm.SessionHome, ".claude")
	if norm.Harness == "agy" {
		loginTarget = path.Join(norm.SessionHome, ".gemini")
	}
	mounts := []mountSpec{
		{Type: "bind", Source: norm.ClientRoot, Target: "/work", ReadOnly: norm.ReadOnlyWork},
		{Type: "volume", Source: norm.LoginVolume, Target: loginTarget, ReadOnly: false},
		{Type: "volume", Source: norm.CacheVolume, Target: path.Join(norm.SessionHome, ".cache"), ReadOnly: false},
	}
	for _, rel := range slices.Sorted(maps.Keys(norm.Overlays)) {
		mounts = append(mounts, mountSpec{
			Type:     "volume",
			Source:   norm.Overlays[rel],
			Target:   path.Join("/work", rel),
			ReadOnly: norm.ReadOnlyWork,
		})
	}
	if norm.BrokerTCPPort == 0 && norm.BrokerSocketPath != "" {
		mounts = append(mounts, mountSpec{
			Type:     "bind",
			Source:   norm.BrokerSocketPath,
			Target:   "/run/acf-git-broker/broker.sock",
			ReadOnly: false,
		})
	}

	envMap := map[string]string{}
	for k, v := range norm.Env {
		if strings.HasPrefix(strings.ToUpper(k), "ACF_GIT_BROKER_") {
			continue
		}
		envMap[k] = v
	}
	if norm.BrokerTCPPort > 0 {
		if strings.TrimSpace(envMap["ACF_EGRESS_PROXY"]) == "" {
			return SessionContainerInfo{}, fmt.Errorf("%w: ACF_EGRESS_PROXY is required when BrokerTCPPort is set", ErrInvalidResourceSpec)
		}
		envMap["ACF_GIT_BROKER_ADDR"] = fmt.Sprintf("host.acf.internal:%d", norm.BrokerTCPPort)
		envMap["ACF_GIT_BROKER_SESSION"] = norm.SessionID
		envMap["ACF_GIT_BROKER_TOKEN"] = norm.BrokerToken
	} else if norm.BrokerSocketPath != "" {
		envMap["ACF_GIT_BROKER_SOCK"] = "/run/acf-git-broker/broker.sock"
		envMap["ACF_GIT_BROKER_TOKEN"] = norm.BrokerToken
	}
	needsForwarder := strings.TrimSpace(envMap["ACF_HOST_PORTS"]) != "" || strings.TrimSpace(envMap["ACF_PORT_FORWARDS"]) != ""
	if needsForwarder && strings.TrimSpace(envMap["ACF_EGRESS_PROXY"]) == "" {
		return SessionContainerInfo{}, fmt.Errorf("%w: ACF_EGRESS_PROXY is required when ACF_HOST_PORTS or ACF_PORT_FORWARDS is set", ErrInvalidResourceSpec)
	}
	// Enforce harness isolation and read-only config invariants unconditionally.
	envMap["HOME"] = norm.SessionHome
	envMap["CLAUDE_CONFIG_DIR"] = path.Join(norm.SessionHome, ".claude")
	envMap["XDG_CACHE_HOME"] = path.Join(norm.SessionHome, ".cache")
	envMap["DISABLE_UPDATES"] = "1"
	envMap["DISABLE_AUTOUPDATER"] = "1"
	envMap["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
	envMap["AGY_CLI_DISABLE_AUTO_UPDATE"] = "true"
	envSlice := make([]string, 0, len(envMap))
	for _, k := range slices.Sorted(maps.Keys(envMap)) {
		envSlice = append(envSlice, k+"="+envMap[k])
	}

	labels := map[string]string{
		LabelManaged: "true",
		LabelKind:    KindSession,
		LabelClient:  norm.ClientID,
		LabelSession: norm.SessionID,
		LabelHarness: norm.Harness,
	}
	if norm.TicketID != "" {
		labels[LabelTicket] = norm.TicketID
	}

	memBytes := int64(norm.Limits.MemoryMB) * 1024 * 1024
	nanoCPUs := int64(math.Round(norm.Limits.CPUs * 1e9))
	pids := int64(norm.Limits.PIDs)
	containerName := "acf-session-" + norm.ClientID + "-" + norm.SessionID

	createReq := map[string]any{
		"Image":      norm.Image,
		"User":       norm.User,
		"WorkingDir": norm.WorkDir,
		"Env":        envSlice,
		"Labels":     labels,
		"Tty":        norm.Tty,
		"OpenStdin":  norm.OpenStdin,
		"HostConfig": map[string]any{
			"Privileged":     false,
			"CapDrop":        []string{"ALL"},
			"SecurityOpt":    []string{"no-new-privileges:true"},
			"ReadonlyRootfs": true,
			"Tmpfs":          map[string]string{"/tmp": sessionTmpfsOpts},
			"Memory":         memBytes,
			"MemorySwap":     memBytes,
			"NanoCpus":       nanoCPUs,
			"PidsLimit":      &pids,
			"NetworkMode":    norm.NetworkName,
			"PidMode":        "",
			"IpcMode":        "",
			"UTSMode":        "",
			"UsernsMode":     "",
			"AutoRemove":     false,
			"Mounts":         mounts,
		},
	}
	if needsForwarder {
		createReq["Entrypoint"] = []string{"/usr/local/factory/bin/factory-entrypoint"}
	}
	if len(norm.Cmd) > 0 {
		createReq["Cmd"] = norm.Cmd
	}

	var created struct {
		ID string `json:"Id"`
	}
	code, err := c.doJSON(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(containerName), createReq, &created)
	if err != nil {
		return SessionContainerInfo{}, err
	}
	if (code != http.StatusCreated && code != http.StatusOK) || created.ID == "" {
		return SessionContainerInfo{}, fmt.Errorf("create session container %q: HTTP %d id=%q", containerName, code, created.ID)
	}
	if err := c.startContainer(ctx, created.ID); err != nil {
		_ = c.forceRemoveContainer(context.Background(), created.ID)
		return SessionContainerInfo{}, fmt.Errorf("start session container %q: %w", containerName, err)
	}
	info, err := c.InspectSessionContainer(ctx, created.ID)
	if err != nil {
		_ = c.forceRemoveContainer(context.Background(), created.ID)
		return SessionContainerInfo{}, err
	}
	return info, nil
}

// StopSessionContainer stops and removes a factory-managed session container without touching client volumes.
func (c *EngineClient) StopSessionContainer(ctx context.Context, containerID string) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	if !containerIDRe.MatchString(containerID) || strings.Contains(containerID, "..") {
		return fmt.Errorf("%w: invalid container id %q", ErrInvalidResourceSpec, containerID)
	}
	cur, found, err := c.inspectContainer(ctx, containerID)
	if err != nil || !found {
		return err
	}
	if cur.Config.Labels[LabelManaged] != "true" || cur.Config.Labels[LabelKind] != KindSession {
		return fmt.Errorf("%w: refusing to stop unmanaged or non-session container %q", ErrResourceDrift, containerID)
	}
	if cur.State.Running {
		if err := c.stopContainer(ctx, cur.ID); err != nil {
			return err
		}
	}
	return c.forceRemoveContainer(ctx, cur.ID)
}

func sessionContainerInfoFromInspect(cur containerInspectObj) (SessionContainerInfo, bool) {
	if cur.Config.Labels[LabelManaged] != "true" || cur.Config.Labels[LabelKind] != KindSession {
		return SessionContainerInfo{}, false
	}
	netName := cur.HostConfig.NetworkMode
	return SessionContainerInfo{
		ID:          cur.ID,
		Name:        strings.TrimPrefix(cur.Name, "/"),
		ClientID:    cur.Config.Labels[LabelClient],
		SessionID:   cur.Config.Labels[LabelSession],
		Harness:     cur.Config.Labels[LabelHarness],
		NetworkName: netName,
		IPAddress:   cur.NetworkSettings.Networks[netName].IPAddress,
		Running:     cur.State.Running,
		Status:      cur.State.Status,
		ExitCode:    cur.State.ExitCode,
		Labels:      maps.Clone(cur.Config.Labels),
	}, true
}

// InspectSessionContainer returns current runtime metadata for one factory-managed session container.
func (c *EngineClient) InspectSessionContainer(ctx context.Context, containerID string) (SessionContainerInfo, error) {
	if err := c.checkReady(); err != nil {
		return SessionContainerInfo{}, err
	}
	if !containerIDRe.MatchString(containerID) || strings.Contains(containerID, "..") {
		return SessionContainerInfo{}, fmt.Errorf("%w: invalid container id %q", ErrInvalidResourceSpec, containerID)
	}
	cur, found, err := c.inspectContainer(ctx, containerID)
	if err != nil {
		return SessionContainerInfo{}, err
	}
	if !found {
		return SessionContainerInfo{}, fmt.Errorf("%w: session container %q not found", ErrEngineUnavailable, containerID)
	}
	info, ok := sessionContainerInfoFromInspect(cur)
	if !ok {
		return SessionContainerInfo{}, fmt.Errorf("%w: container %q is not a factory-managed session", ErrResourceDrift, containerID)
	}
	return info, nil
}

// ListSessionContainers returns all factory-managed session containers (running and stopped).
func (c *EngineClient) ListSessionContainers(ctx context.Context) ([]SessionContainerInfo, error) {
	if err := c.checkReady(); err != nil {
		return nil, err
	}
	filterJSON, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true", LabelKind + "=" + KindSession}})
	var listed []struct {
		ID string `json:"Id"`
	}
	code, err := c.doJSON(ctx, http.MethodGet, "/containers/json?all=true&filters="+url.QueryEscape(string(filterJSON)), nil, &listed)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("list session containers: HTTP %d", code)
	}
	out := make([]SessionContainerInfo, 0, len(listed))
	for _, item := range listed {
		if item.ID == "" {
			continue
		}
		cur, found, err := c.inspectContainer(ctx, item.ID)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		info, ok := sessionContainerInfoFromInspect(cur)
		if !ok {
			continue
		}
		out = append(out, info)
	}
	return out, nil
}

// EngineMemorySnapshot reports total engine memory and bytes reserved across running factory-managed containers.
func (c *EngineClient) EngineMemorySnapshot(ctx context.Context) (MemorySnapshot, error) {
	if err := c.checkReady(); err != nil {
		return MemorySnapshot{}, err
	}
	var info struct {
		MemTotal int64 `json:"MemTotal"`
	}
	code, err := c.doJSON(ctx, http.MethodGet, "/info", nil, &info)
	if err != nil {
		return MemorySnapshot{}, err
	}
	if code != http.StatusOK || info.MemTotal <= 0 {
		return MemorySnapshot{}, fmt.Errorf("%w: engine /info returned HTTP %d memTotal=%d", ErrEngineUnavailable, code, info.MemTotal)
	}
	filterJSON, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true"}})
	var running []struct {
		ID string `json:"Id"`
	}
	code, err = c.doJSON(ctx, http.MethodGet, "/containers/json?filters="+url.QueryEscape(string(filterJSON)), nil, &running)
	if err != nil {
		return MemorySnapshot{}, err
	}
	if code != http.StatusOK {
		return MemorySnapshot{}, fmt.Errorf("list managed containers: HTTP %d", code)
	}
	var reserved int64
	for _, rc := range running {
		if rc.ID == "" {
			continue
		}
		cur, found, err := c.inspectContainer(ctx, rc.ID)
		if err != nil {
			return MemorySnapshot{}, err
		}
		if found && cur.State.Running && cur.HostConfig.Memory > 0 {
			reserved += cur.HostConfig.Memory
		}
	}
	avail := info.MemTotal - reserved
	if avail < 0 {
		avail = 0
	}
	return MemorySnapshot{TotalBytes: info.MemTotal, ReservedBytes: reserved, AvailableBytes: avail}, nil
}

func (c *EngineClient) initOverlayVolumes(ctx context.Context, clientID, image, user, sessionHome string, vols []string) error {
	for _, vol := range vols {
		if err := c.initOneOverlayVolume(ctx, clientID, image, user, sessionHome, vol); err != nil {
			return err
		}
	}
	return nil
}

func (c *EngineClient) initOneOverlayVolume(ctx context.Context, clientID, image, user, sessionHome, vol string) error {
	mem := int64(32 * 1024 * 1024)
	pids := int64(16)
	req := map[string]any{
		"Image":      image,
		"User":       user,
		"Entrypoint": []string{"/usr/local/factory/bin/factory-forwarder", "--version"},
		"Labels": map[string]string{
			LabelManaged: "true",
			LabelKind:    "volume-init",
			LabelClient:  clientID,
		},
		"HostConfig": map[string]any{
			"Privileged":     false,
			"CapDrop":        []string{"ALL"},
			"SecurityOpt":    []string{"no-new-privileges:true"},
			"ReadonlyRootfs": true,
			"NetworkMode":    "none",
			"Memory":         mem,
			"MemorySwap":     mem,
			"PidsLimit":      &pids,
			"Mounts": []mountSpec{
				{Type: "volume", Source: vol, Target: path.Join(sessionHome, ".cache"), ReadOnly: false},
			},
		},
	}
	var created struct {
		ID string `json:"Id"`
	}
	code, err := c.doJSON(ctx, http.MethodPost, "/containers/create", req, &created)
	if err != nil {
		return fmt.Errorf("create overlay init container: %w", err)
	}
	if (code != http.StatusCreated && code != http.StatusOK) || created.ID == "" {
		return fmt.Errorf("create overlay init container: HTTP %d id=%q", code, created.ID)
	}
	defer func() { _ = c.forceRemoveContainer(context.Background(), created.ID) }()
	if err := c.startContainer(ctx, created.ID); err != nil {
		return fmt.Errorf("start overlay init container: %w", err)
	}
	var waitResp struct {
		StatusCode int `json:"StatusCode"`
	}
	code, err = c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(created.ID)+"/wait", nil, &waitResp)
	if err != nil {
		return fmt.Errorf("wait overlay init container: %w", err)
	}
	if code != http.StatusOK || waitResp.StatusCode != 0 {
		return fmt.Errorf("overlay volume ownership init failed (HTTP %d exit %d)", code, waitResp.StatusCode)
	}
	return nil
}

func (c *EngineClient) verifyManagedClientNetwork(ctx context.Context, name, clientID string) error {
	var cur networkObj
	code, err := c.doJSON(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, &cur)
	if err != nil {
		return err
	}
	if code == http.StatusNotFound {
		return fmt.Errorf("%w: client internal network %q not found", ErrResourceDrift, name)
	}
	if code != http.StatusOK {
		return fmt.Errorf("inspect network %q: HTTP %d", name, code)
	}
	if !cur.Internal || cur.EnableIPv6 || cur.Driver != "bridge" || !isManagedNet(cur.Labels, clientID) || cur.ID == "" {
		return fmt.Errorf("%w: network %q failed isolation check (driver=%q internal=%t ipv6=%t)", ErrResourceDrift, name, cur.Driver, cur.Internal, cur.EnableIPv6)
	}
	return nil
}

func (c *EngineClient) verifyManagedVolume(ctx context.Context, name string, want map[string]string, strictClient bool) error {
	var cur volumeObj
	code, err := c.doJSON(ctx, http.MethodGet, "/volumes/"+url.PathEscape(name), nil, &cur)
	if err != nil {
		return err
	}
	if code == http.StatusNotFound {
		return fmt.Errorf("%w: managed volume %q not found", ErrResourceDrift, name)
	}
	if code != http.StatusOK {
		return fmt.Errorf("inspect volume %q: HTTP %d", name, code)
	}
	return checkVolumeLabels(name, cur.Labels, want, strictClient)
}

func normalizeAndValidateSessionSpec(spec SessionContainerSpec) (SessionContainerSpec, error) {
	if !clientIDRe.MatchString(spec.SessionID) {
		return SessionContainerSpec{}, fmt.Errorf("%w: invalid session id %q", ErrInvalidResourceSpec, spec.SessionID)
	}
	if !clientIDRe.MatchString(spec.ClientID) {
		return SessionContainerSpec{}, fmt.Errorf("%w: invalid client id %q", ErrInvalidResourceSpec, spec.ClientID)
	}
	if !slices.Contains(phase1Harns, spec.Harness) {
		return SessionContainerSpec{}, fmt.Errorf("%w: unsupported harness %q", ErrInvalidResourceSpec, spec.Harness)
	}
	if spec.TicketID != "" && !ticketIDRe.MatchString(spec.TicketID) {
		return SessionContainerSpec{}, fmt.Errorf("%w: invalid ticket id %q", ErrInvalidResourceSpec, spec.TicketID)
	}
	spec.Image = strings.TrimSpace(spec.Image)
	if spec.Image == "" || hasControlOrSpace(spec.Image) {
		return SessionContainerSpec{}, fmt.Errorf("%w: invalid image %q", ErrInvalidResourceSpec, spec.Image)
	}

	root, err := validateClientRootPath(spec.ClientRoot)
	if err != nil {
		return SessionContainerSpec{}, err
	}
	spec.ClientRoot = root

	spec.WorkDir = cmp.Or(strings.TrimSpace(spec.WorkDir), "/work")
	if !path.IsAbs(spec.WorkDir) || slices.Contains(strings.Split(spec.WorkDir, "/"), "..") || hasControlChars(spec.WorkDir) {
		return SessionContainerSpec{}, fmt.Errorf("%w: invalid workdir %q", ErrInvalidResourceSpec, spec.WorkDir)
	}
	spec.WorkDir = path.Clean(spec.WorkDir)
	if spec.WorkDir != "/work" && !strings.HasPrefix(spec.WorkDir, "/work/") {
		return SessionContainerSpec{}, fmt.Errorf("%w: workdir %q must stay inside /work", ErrInvalidResourceSpec, spec.WorkDir)
	}

	spec.SessionHome = cmp.Or(strings.TrimSpace(spec.SessionHome), defaultSessionHome)
	if !path.IsAbs(spec.SessionHome) || strings.Contains(spec.SessionHome, "..") || hasControlOrSpace(spec.SessionHome) {
		return SessionContainerSpec{}, fmt.Errorf("%w: invalid session home %q", ErrInvalidResourceSpec, spec.SessionHome)
	}
	spec.SessionHome = path.Clean(spec.SessionHome)
	if spec.SessionHome == "/" || spec.SessionHome == "/root" || strings.HasPrefix(spec.SessionHome, "/root/") || spec.SessionHome == "/work" || strings.HasPrefix(spec.SessionHome, "/work/") {
		return SessionContainerSpec{}, fmt.Errorf("%w: unsafe session home %q", ErrInvalidResourceSpec, spec.SessionHome)
	}

	spec.User = cmp.Or(strings.TrimSpace(spec.User), defaultSessionUser)
	if err := validateNonRootUser(spec.User); err != nil {
		return SessionContainerSpec{}, err
	}

	wantNet := "acf-net-" + spec.ClientID
	spec.NetworkName = cmp.Or(strings.TrimSpace(spec.NetworkName), wantNet)
	if spec.NetworkName != wantNet {
		return SessionContainerSpec{}, fmt.Errorf("%w: session network %q must match %q", ErrInvalidResourceSpec, spec.NetworkName, wantNet)
	}
	if !volumeNameRe.MatchString(spec.LoginVolume) || strings.Contains(spec.LoginVolume, "..") {
		return SessionContainerSpec{}, fmt.Errorf("%w: invalid login volume %q", ErrInvalidResourceSpec, spec.LoginVolume)
	}
	spec.CacheVolume = cmp.Or(strings.TrimSpace(spec.CacheVolume), "acf-cache-"+spec.ClientID)
	if spec.CacheVolume != "acf-cache-"+spec.ClientID {
		return SessionContainerSpec{}, fmt.Errorf("%w: cache volume %q must match acf-cache-%s", ErrInvalidResourceSpec, spec.CacheVolume, spec.ClientID)
	}

	if len(spec.Overlays) > 0 {
		cleanOverlays := make(map[string]string, len(spec.Overlays))
		for rel, vol := range spec.Overlays {
			if rel == "" || path.IsAbs(rel) || strings.HasPrefix(rel, "/") || hasControlChars(rel) || slices.Contains(strings.Split(rel, "/"), "..") {
				return SessionContainerSpec{}, fmt.Errorf("%w: invalid overlay path %q", ErrInvalidResourceSpec, rel)
			}
			cRel := path.Clean(rel)
			if cRel == "." || cRel == ".." || strings.HasPrefix(cRel, "../") {
				return SessionContainerSpec{}, fmt.Errorf("%w: invalid overlay path %q", ErrInvalidResourceSpec, rel)
			}
			if !volumeNameRe.MatchString(vol) || strings.Contains(vol, "..") {
				return SessionContainerSpec{}, fmt.Errorf("%w: invalid overlay volume %q", ErrInvalidResourceSpec, vol)
			}
			if _, dup := cleanOverlays[cRel]; dup {
				return SessionContainerSpec{}, fmt.Errorf("%w: duplicate overlay path %q", ErrInvalidResourceSpec, cRel)
			}
			cleanOverlays[cRel] = vol
		}
		spec.Overlays = cleanOverlays
	}

	if spec.Limits.MemoryMB < 6 || spec.Limits.MemoryMB > 1<<20 {
		return SessionContainerSpec{}, fmt.Errorf("%w: memory limit %d MB out of bounds [6, %d]", ErrInvalidResourceSpec, spec.Limits.MemoryMB, 1<<20)
	}
	if spec.Limits.PIDs <= 0 {
		return SessionContainerSpec{}, fmt.Errorf("%w: PID limit must be positive", ErrInvalidResourceSpec)
	}
	if math.IsNaN(spec.Limits.CPUs) || math.IsInf(spec.Limits.CPUs, 0) || spec.Limits.CPUs < 0.01 || spec.Limits.CPUs > 1024 || int64(math.Round(spec.Limits.CPUs*1e9)) <= 0 {
		return SessionContainerSpec{}, fmt.Errorf("%w: CPU limit %v out of bounds [0.01, 1024]", ErrInvalidResourceSpec, spec.Limits.CPUs)
	}
	for k, v := range spec.Env {
		if !envKeyRe.MatchString(k) {
			return SessionContainerSpec{}, fmt.Errorf("%w: invalid env key %q", ErrInvalidResourceSpec, k)
		}
		if strings.ContainsAny(v, "\x00\r\n") {
			return SessionContainerSpec{}, fmt.Errorf("%w: env value for %q contains control characters", ErrInvalidResourceSpec, k)
		}
	}
	if spec.BrokerTCPPort < 0 || spec.BrokerTCPPort > 65535 {
		return SessionContainerSpec{}, fmt.Errorf("%w: broker TCP port %d out of bounds [0, 65535]", ErrInvalidResourceSpec, spec.BrokerTCPPort)
	}
	if spec.BrokerTCPPort > 0 {
		if strings.TrimSpace(spec.BrokerToken) == "" {
			return SessionContainerSpec{}, fmt.Errorf("%w: broker token is required when broker TCP port is set", ErrInvalidResourceSpec)
		}
		if strings.ContainsAny(spec.BrokerToken, "\x00\r\n") {
			return SessionContainerSpec{}, fmt.Errorf("%w: broker token contains control characters", ErrInvalidResourceSpec)
		}
	}
	if sock := strings.TrimSpace(spec.BrokerSocketPath); sock != "" {
		if strings.TrimSpace(spec.BrokerToken) == "" {
			return SessionContainerSpec{}, fmt.Errorf("%w: broker token is required when broker socket is set", ErrInvalidResourceSpec)
		}
		if strings.ContainsAny(spec.BrokerToken, "\x00\r\n") {
			return SessionContainerSpec{}, fmt.Errorf("%w: broker token contains control characters", ErrInvalidResourceSpec)
		}
		if !filepath.IsAbs(sock) || strings.ContainsRune(sock, '\x00') {
			return SessionContainerSpec{}, fmt.Errorf("%w: broker socket %q must be an absolute path", ErrInvalidResourceSpec, sock)
		}
		cleanSock := filepath.Clean(sock)
		fi, err := os.Lstat(cleanSock)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.Mode()&os.ModeSocket == 0 {
			return SessionContainerSpec{}, fmt.Errorf("%w: broker socket %q must be an existing non-symlink unix socket", ErrInvalidResourceSpec, sock)
		}
		resolved, err := filepath.EvalSymlinks(cleanSock)
		if err != nil || resolved != cleanSock {
			return SessionContainerSpec{}, fmt.Errorf("%w: broker socket %q traverses a symlink", ErrInvalidResourceSpec, sock)
		}
		spec.BrokerSocketPath = cleanSock
	}
	return spec, nil
}

func validateClientRootPath(raw string) (string, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || !filepath.IsAbs(raw) || slices.Contains(strings.Split(filepath.ToSlash(raw), "/"), "..") {
		return "", fmt.Errorf("%w: client root %q must be a clean absolute path", ErrInvalidResourceSpec, raw)
	}
	clean := filepath.Clean(raw)
	if clean == string(filepath.Separator) {
		return "", fmt.Errorf("%w: client root cannot be /", ErrInvalidResourceSpec)
	}
	for _, seg := range strings.Split(filepath.ToSlash(clean), "/") {
		if strings.EqualFold(seg, ".ssh") {
			return "", fmt.Errorf("%w: client root %q cannot reference .ssh", ErrInvalidResourceSpec, clean)
		}
	}
	fi, err := os.Lstat(clean)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return "", fmt.Errorf("%w: client root %q must be an existing non-symlink directory", ErrInvalidResourceSpec, clean)
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || resolved != clean {
		return "", fmt.Errorf("%w: client root %q traverses a symlink", ErrInvalidResourceSpec, clean)
	}
	if _, err := os.Lstat(filepath.Join(clean, ".ssh")); err == nil || !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: client root %q cannot contain .ssh", ErrInvalidResourceSpec, clean)
	}
	return clean, nil
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func validateNonRootUser(raw string) error {
	uidStr, gidStr, ok := strings.Cut(raw, ":")
	if !ok || uidStr == "" || gidStr == "" || strings.HasPrefix(uidStr, "0") || strings.HasPrefix(gidStr, "0") {
		return fmt.Errorf("%w: session user %q must be non-root numeric uid:gid", ErrInvalidResourceSpec, raw)
	}
	uid, errU := strconv.Atoi(uidStr)
	gid, errG := strconv.Atoi(gidStr)
	if errU != nil || errG != nil || uid <= 0 || gid <= 0 || strconv.Itoa(uid) != uidStr || strconv.Itoa(gid) != gidStr {
		return fmt.Errorf("%w: session user %q must be positive numeric uid:gid", ErrInvalidResourceSpec, raw)
	}
	return nil
}

type ttyConn struct {
	conn net.Conn
	br   *bufio.Reader
}

func (t *ttyConn) Read(p []byte) (int, error)  { return t.br.Read(p) }
func (t *ttyConn) Write(p []byte) (int, error) { return t.conn.Write(p) }
func (t *ttyConn) Close() error                { return t.conn.Close() }

// AttachContainerTTY upgrades a connection to Docker Engine's /containers/{id}/attach
// endpoint for a factory-managed session container.
func (c *EngineClient) AttachContainerTTY(ctx context.Context, containerID string) (io.ReadWriteCloser, error) {
	if err := c.checkReady(); err != nil {
		return nil, err
	}
	if _, err := c.InspectSessionContainer(ctx, containerID); err != nil {
		return nil, err
	}
	netw, addr, _, err := parseEngineEndpoint(c.info.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid engine endpoint: %w", ErrEngineUnavailable, err)
	}
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, netw, addr)
	if err != nil {
		return nil, fmt.Errorf("%w: dial attach socket: %w", ErrEngineUnavailable, err)
	}
	target := "/containers/" + url.PathEscape(containerID) + "/attach?stream=1&stdin=1&stdout=1&stderr=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+target, nil)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write attach upgrade request: %w", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read attach upgrade response: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("attach container %q: unexpected HTTP %d", containerID, resp.StatusCode)
	}
	return &ttyConn{conn: conn, br: br}, nil
}

// ResizeContainerTTY resizes the TTY of a factory-managed session container.
func (c *EngineClient) ResizeContainerTTY(ctx context.Context, containerID string, cols, rows int) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("%w: invalid tty dimensions %dx%d", ErrInvalidResourceSpec, cols, rows)
	}
	if _, err := c.InspectSessionContainer(ctx, containerID); err != nil {
		return err
	}
	endpoint := fmt.Sprintf("/containers/%s/resize?h=%d&w=%d", url.PathEscape(containerID), rows, cols)
	code, err := c.doJSON(ctx, http.MethodPost, endpoint, nil, nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNoContent {
		return fmt.Errorf("resize container %q: HTTP %d", containerID, code)
	}
	return nil
}

// RunPostCreateCommand executes a devcontainer postCreateCommand strictly inside a
// factory-managed session container as the container's non-root user.
func (c *EngineClient) RunPostCreateCommand(ctx context.Context, containerID string, cmd []string) (ExecResult, error) {
	if len(cmd) == 0 {
		return ExecResult{}, fmt.Errorf("%w: empty postCreateCommand", ErrInvalidResourceSpec)
	}
	if _, err := c.InspectSessionContainer(ctx, containerID); err != nil {
		return ExecResult{}, err
	}
	return c.ExecContainer(ctx, containerID, cmd)
}

// ProbeLoginStatus checks whether a managed harness login volume contains a credential file
// and whether any embedded expiry timestamp has passed. Does not import internal/clients.
func (c *EngineClient) ProbeLoginStatus(ctx context.Context, clientID, harness, loginVolume string) (hasToken bool, expired bool, err error) {
	if err := c.checkReady(); err != nil {
		return false, false, err
	}
	if !clientIDRe.MatchString(clientID) || !slices.Contains(phase1Harns, harness) || !volumeNameRe.MatchString(loginVolume) || strings.Contains(loginVolume, "..") {
		return false, false, fmt.Errorf("%w: invalid login probe inputs", ErrInvalidResourceSpec)
	}
	if err := c.verifyManagedVolume(ctx, loginVolume, map[string]string{
		LabelManaged: "true", LabelKind: KindLogin, LabelHarness: harness,
	}, false); err != nil {
		return false, false, err
	}
	sessions, err := c.ListSessionContainers(ctx)
	if err != nil {
		return false, false, err
	}
	var targetContainer, targetImage string
	for _, s := range sessions {
		if s.Running && s.ClientID == clientID && s.Harness == harness {
			targetContainer = s.ID
			break
		}
		if targetImage == "" {
			if cur, found, iErr := c.inspectContainer(ctx, s.ID); iErr == nil && found && cur.Config.Image != "" {
				targetImage = cur.Config.Image
			}
		}
	}
	if targetContainer != "" {
		return c.probeLoginInContainer(ctx, targetContainer, harness)
	}
	if targetImage == "" {
		return false, false, nil
	}
	mem := int64(32 * 1024 * 1024)
	pids := int64(16)
	req := map[string]any{
		"Image": targetImage,
		"User":  defaultSessionUser,
		"Cmd":   []string{"sh", "-c", loginProbeScript(harness, "/login")},
		"Labels": map[string]string{
			LabelManaged: "true", LabelKind: "login-probe", LabelClient: clientID, LabelHarness: harness,
		},
		"HostConfig": map[string]any{
			"Privileged":     false,
			"CapDrop":        []string{"ALL"},
			"SecurityOpt":    []string{"no-new-privileges:true"},
			"ReadonlyRootfs": true,
			"NetworkMode":    "none",
			"Memory":         mem,
			"MemorySwap":     mem,
			"PidsLimit":      &pids,
			"Mounts": []mountSpec{
				{Type: "volume", Source: loginVolume, Target: "/login", ReadOnly: true},
			},
		},
	}
	var created idResp
	code, err := c.doJSON(ctx, http.MethodPost, "/containers/create", req, &created)
	if err != nil || (code != http.StatusCreated && code != http.StatusOK) || created.ID == "" {
		return false, false, cmp.Or(err, fmt.Errorf("create login probe container: HTTP %d", code))
	}
	defer func() { _ = c.forceRemoveContainer(context.Background(), created.ID) }()
	if err := c.startContainer(ctx, created.ID); err != nil {
		return false, false, err
	}
	var waitResp struct {
		StatusCode int `json:"StatusCode"`
	}
	if _, err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(created.ID)+"/wait", nil, &waitResp); err != nil {
		return false, false, err
	}
	return parseLoginProbeExit(waitResp.StatusCode), waitResp.StatusCode == 20, nil
}

func (c *EngineClient) probeLoginInContainer(ctx context.Context, containerID, harness string) (bool, bool, error) {
	dir := defaultSessionHome + "/.claude"
	if harness == "agy" {
		dir = defaultSessionHome + "/.gemini"
	}
	res, err := c.ExecContainer(ctx, containerID, []string{"sh", "-c", loginProbeScript(harness, dir)})
	if err != nil {
		return false, false, err
	}
	return parseLoginProbeExit(res.ExitCode), res.ExitCode == 20, nil
}

func parseLoginProbeExit(code int) bool {
	return code == 0 || code == 20
}

func loginProbeScript(harness, dir string) string {
	files := ".credentials.json credentials.json .claude.json"
	if harness == "agy" {
		files = "oauth_creds.json credentials.json google_accounts.json"
	}
	now := time.Now().Unix()
	return fmt.Sprintf(`for f in %s; do p="%s/$f"; if [ -s "$p" ]; then exp=$(grep -oE '"(expires_at|expiry_date|expiresAt)"[[:space:]]*:[[:space:]]*[0-9]+' "$p" 2>/dev/null | head -n1 | grep -oE '[0-9]+$'); if [ -n "$exp" ]; then [ "${#exp}" -ge 13 ] && exp=$((exp / 1000)); [ "$exp" -le %d ] && exit 20; fi; exit 0; fi; done; exit 10`, files, dir, now)
}
