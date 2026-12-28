package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// KindService is the container and volume kind label for per-session service containers.
	KindService = "service"
	// KindSessionPrivate is the network kind label for per-session private service networks.
	KindSessionPrivate = "session-private"
	// LabelService records the logical service name on managed service containers and volumes.
	LabelService = "acf.factory.service"

	// DefaultServiceMemoryMB is the default per-service container memory cap (512 MB).
	DefaultServiceMemoryMB = 512

	defaultServiceImagePostgres = "postgres:16-alpine"
	defaultServiceImageMySQL    = "mysql:8.4"
	defaultServiceUserPostgres  = "70:70"
	defaultServiceUserMySQL     = "999:999"
	defaultServiceCPUs          = 1.0
	defaultServicePIDs          = 256
	defaultServiceHealthTimeout = 30 * time.Second
	serviceHealthPollInterval   = 200 * time.Millisecond
)

// ServiceKind identifies a supported per-session database service.
type ServiceKind string

const (
	ServicePostgres ServiceKind = "postgres"
	ServiceMySQL    ServiceKind = "mysql"
)

// ErrServiceFailed indicates a service container failed to start or pass its health check.
var ErrServiceFailed = errors.New("service container failed")

var serviceNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

type idResp struct {
	ID string `json:"Id"`
}

// ServiceContainerSpec defines inputs to start one hardened per-session service container.
type ServiceContainerSpec struct {
	SessionID, ClientID, Name string
	Kind                      ServiceKind
	Image, NetworkName, User  string
	MemoryMB, PIDs            int
	CPUs                      float64
	PersistData               bool
	Env                       map[string]string
	Cmd, HealthcheckCmd       []string
	HealthTimeout             time.Duration
}

// ServiceContainerInfo summarizes a running factory-managed service container.
type ServiceContainerInfo struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	ServiceName string            `json:"service_name"`
	Kind        ServiceKind       `json:"kind"`
	ClientID    string            `json:"client_id"`
	SessionID   string            `json:"session_id"`
	NetworkName string            `json:"network_name"`
	IPAddress   string            `json:"ip_address,omitempty"`
	VolumeName  string            `json:"volume_name,omitempty"`
	Running     bool              `json:"running"`
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels,omitempty"`
}

func sessionServiceNetworkName(clientID, sessionID string) string {
	return "acf-svc-net-" + clientID + "-" + sessionID
}

// StartServiceContainer validates spec, ensures the session's private internal network,
// optionally ensures a per-client persistent data volume, starts the hardened service
// container, and waits for its health check. Fails closed with a service-specific error.
func (c *EngineClient) StartServiceContainer(ctx context.Context, spec ServiceContainerSpec) (ServiceContainerInfo, error) {
	if err := c.checkReady(); err != nil {
		return ServiceContainerInfo{}, err
	}
	norm, dataDir, err := normalizeAndValidateServiceSpec(spec)
	if err != nil {
		return ServiceContainerInfo{}, err
	}
	if wantNet := sessionServiceNetworkName(norm.ClientID, norm.SessionID); norm.NetworkName != wantNet {
		return ServiceContainerInfo{}, fmt.Errorf("%w: service %q (%s): %w: network %q must be session private network %q", ErrServiceFailed, norm.Name, norm.Kind, ErrResourceDrift, norm.NetworkName, wantNet)
	}
	if err := c.ensureSessionPrivateNetwork(ctx, norm.NetworkName, norm.ClientID, norm.SessionID); err != nil {
		return ServiceContainerInfo{}, fmt.Errorf("%w: service %q (%s): %w", ErrServiceFailed, norm.Name, norm.Kind, err)
	}

	mounts, volName := []mountSpec{}, ""
	if norm.PersistData {
		volName = "acf-svc-" + norm.ClientID + "-" + norm.Name
		volLabels := map[string]string{LabelManaged: "true", LabelClient: norm.ClientID, LabelKind: KindService, LabelService: norm.Name}
		if err := c.ensureVolume(ctx, volName, volLabels, true); err != nil {
			return ServiceContainerInfo{}, fmt.Errorf("%w: service %q (%s): %w", ErrServiceFailed, norm.Name, norm.Kind, err)
		}
		mounts = append(mounts, mountSpec{Type: "volume", Source: volName, Target: dataDir, ReadOnly: false})
	}

	envSlice := make([]string, 0, len(norm.Env))
	for _, k := range slices.Sorted(maps.Keys(norm.Env)) {
		envSlice = append(envSlice, k+"="+norm.Env[k])
	}
	labels := map[string]string{LabelManaged: "true", LabelKind: KindService, LabelClient: norm.ClientID, LabelSession: norm.SessionID, LabelService: norm.Name}
	memBytes, nanoCPUs, pids := int64(norm.MemoryMB)*1024*1024, int64(math.Round(norm.CPUs*1e9)), int64(norm.PIDs)
	createReq := map[string]any{
		"Image": norm.Image, "User": norm.User, "Env": envSlice, "Labels": labels,
		"HostConfig": map[string]any{
			"Privileged": false, "CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges:true"},
			"Memory": memBytes, "MemorySwap": memBytes, "NanoCpus": nanoCPUs, "PidsLimit": &pids,
			"NetworkMode": norm.NetworkName, "PidMode": "", "IpcMode": "", "UTSMode": "", "UsernsMode": "",
			"AutoRemove": false, "Mounts": mounts,
		},
		"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{norm.NetworkName: map[string]any{"Aliases": []string{norm.Name}}}},
	}
	if len(norm.Cmd) > 0 {
		createReq["Cmd"] = norm.Cmd
	}

	var created idResp
	createPath := "/containers/create?name=" + url.QueryEscape("acf-svc-"+norm.ClientID+"-"+norm.SessionID+"-"+norm.Name)
	code, created, detail, err := c.createComposeContainer(ctx, createPath, createReq)
	if err == nil && code == http.StatusNotFound {
		if pullErr := c.pullImage(ctx, norm.Image); pullErr != nil {
			return ServiceContainerInfo{}, fmt.Errorf("%w: service %q (%s): pull (%s): %v", ErrServiceFailed, norm.Name, norm.Kind, norm.Image, pullErr)
		}
		code, created, detail, err = c.createComposeContainer(ctx, createPath, createReq)
	}
	if err != nil || (code != http.StatusCreated && code != http.StatusOK) || created.ID == "" {
		reason := detail
		if err != nil {
			reason = err.Error()
		} else if reason == "" {
			reason = "empty container id"
		}
		return ServiceContainerInfo{}, fmt.Errorf("%w: service %q (%s): create (HTTP %d): %s", ErrServiceFailed, norm.Name, norm.Kind, code, reason)
	}
	removeAnonVols := !norm.PersistData
	if err := c.startContainer(ctx, created.ID); err != nil {
		_ = c.deleteResource(context.Background(), fmt.Sprintf("/containers/%s?force=true&v=%t", url.PathEscape(created.ID), removeAnonVols), "container", created.ID)
		return ServiceContainerInfo{}, fmt.Errorf("%w: service %q (%s): start: %w", ErrServiceFailed, norm.Name, norm.Kind, err)
	}
	cur, err := c.waitServiceHealthy(ctx, created.ID, norm)
	if err != nil {
		_ = c.deleteResource(context.Background(), fmt.Sprintf("/containers/%s?force=true&v=%t", url.PathEscape(created.ID), removeAnonVols), "container", created.ID)
		return ServiceContainerInfo{}, err
	}
	return ServiceContainerInfo{
		ID: cur.ID, Name: strings.TrimPrefix(cur.Name, "/"), ServiceName: norm.Name,
		Kind: norm.Kind, ClientID: norm.ClientID, SessionID: norm.SessionID,
		NetworkName: norm.NetworkName, IPAddress: cur.NetworkSettings.Networks[norm.NetworkName].IPAddress,
		VolumeName: volName, Running: cur.State.Running, Status: cur.State.Status, Labels: maps.Clone(cur.Config.Labels),
	}, nil
}

// ConnectSessionServiceNetwork verifies sessionContainerID is a managed KindSession container
// for clientID/sessionID and attaches it to the session's private service network.
func (c *EngineClient) ConnectSessionServiceNetwork(ctx context.Context, sessionContainerID, clientID, sessionID string) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	if !containerIDRe.MatchString(sessionContainerID) || strings.Contains(sessionContainerID, "..") || !clientIDRe.MatchString(clientID) || !clientIDRe.MatchString(sessionID) {
		return fmt.Errorf("%w: invalid session container, client, or session id", ErrInvalidResourceSpec)
	}
	cur, found, err := c.inspectContainer(ctx, sessionContainerID)
	if err != nil {
		return err
	}
	if !found || cur.Config.Labels[LabelManaged] != "true" || cur.Config.Labels[LabelKind] != KindSession ||
		cur.Config.Labels[LabelClient] != clientID || cur.Config.Labels[LabelSession] != sessionID {
		return fmt.Errorf("%w: container %q is not a managed session container for client %q session %q", ErrResourceDrift, sessionContainerID, clientID, sessionID)
	}
	netName := sessionServiceNetworkName(clientID, sessionID)
	if err := c.ensureSessionPrivateNetwork(ctx, netName, clientID, sessionID); err != nil {
		return err
	}
	if _, connected := cur.NetworkSettings.Networks[netName]; connected {
		return nil
	}
	code, err := c.doJSON(ctx, http.MethodPost, "/networks/"+url.PathEscape(netName)+"/connect", map[string]string{"Container": cur.ID}, nil)
	if err != nil && code != http.StatusForbidden && code != http.StatusConflict {
		return err
	}
	if err == nil && code != http.StatusOK && code != http.StatusNoContent {
		return fmt.Errorf("connect container %q to %q: HTTP %d", cur.ID, netName, code)
	}
	return nil
}

func (c *EngineClient) ensureSessionPrivateNetwork(ctx context.Context, name, clientID, sessionID string) error {
	var cur networkObj
	if code, err := c.doJSON(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, &cur); err != nil {
		return err
	} else if code == http.StatusOK {
		if !cur.Internal || cur.EnableIPv6 || cur.Driver != "bridge" || cur.ID == "" ||
			cur.Labels[LabelManaged] != "true" || cur.Labels[LabelKind] != KindSessionPrivate ||
			cur.Labels[LabelClient] != clientID || cur.Labels[LabelSession] != sessionID {
			return fmt.Errorf("%w: session private network %q failed isolation check (driver=%q internal=%t ipv6=%t)", ErrResourceDrift, name, cur.Driver, cur.Internal, cur.EnableIPv6)
		}
		return nil
	} else if code != http.StatusNotFound {
		return fmt.Errorf("inspect network %q: unexpected HTTP %d", name, code)
	}
	req := map[string]any{
		"Name": name, "Driver": "bridge", "CheckDuplicate": true, "Internal": true, "EnableIPv6": false,
		"Labels": map[string]string{LabelManaged: "true", LabelKind: KindSessionPrivate, LabelClient: clientID, LabelSession: sessionID},
	}
	var created idResp
	if code, err := c.doJSON(ctx, http.MethodPost, "/networks/create", req, &created); err != nil {
		return err
	} else if (code != http.StatusOK && code != http.StatusCreated) || created.ID == "" {
		return fmt.Errorf("create network %q: HTTP %d id=%q", name, code, created.ID)
	}
	return nil
}

func (c *EngineClient) waitServiceHealthy(ctx context.Context, containerID string, norm ServiceContainerSpec) (containerInspectObj, error) {
	deadline := time.Now().Add(norm.HealthTimeout)
	var lastDetail string
	for {
		cur, found, err := c.inspectContainer(ctx, containerID)
		if err != nil {
			return containerInspectObj{}, fmt.Errorf("%w: service %q (%s): inspect: %w", ErrServiceFailed, norm.Name, norm.Kind, err)
		}
		if !found || !cur.State.Running {
			return containerInspectObj{}, fmt.Errorf("%w: service %q (%s) unavailable (found=%t status=%q exit=%d)", ErrServiceFailed, norm.Name, norm.Kind, found, cur.State.Status, cur.State.ExitCode)
		}
		if len(norm.HealthcheckCmd) == 0 {
			return cur, nil
		}
		execCtx, cancel := context.WithDeadline(ctx, deadline)
		res, execErr := c.ExecContainer(execCtx, cur.ID, norm.HealthcheckCmd)
		cancel()
		if execErr == nil && res.ExitCode == 0 {
			return cur, nil
		}
		if execErr != nil {
			if !errors.Is(execErr, context.DeadlineExceeded) || lastDetail == "" {
				lastDetail = execErr.Error()
			}
		} else {
			lastDetail = strings.TrimSpace(cmp.Or(res.Stderr, res.Stdout, fmt.Sprintf("exit code %d", res.ExitCode)))
		}
		if remaining := time.Until(deadline); remaining > 0 {
			timer := time.NewTimer(min(serviceHealthPollInterval, remaining))
			select {
			case <-ctx.Done():
				timer.Stop()
				return containerInspectObj{}, fmt.Errorf("%w: service %q (%s) cancelled: %w", ErrServiceFailed, norm.Name, norm.Kind, ctx.Err())
			case <-timer.C:
			}
		}
		if time.Until(deadline) <= 0 {
			return containerInspectObj{}, fmt.Errorf("%w: service %q (%s) failed health check: %s", ErrServiceFailed, norm.Name, norm.Kind, lastDetail)
		}
	}
}

// StopSessionServices stops and removes all factory-managed service containers and the
// per-session private network for sessionID. Persistent per-client data volumes are preserved.
func (c *EngineClient) StopSessionServices(ctx context.Context, sessionID string) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	if !clientIDRe.MatchString(sessionID) {
		return fmt.Errorf("%w: invalid session id %q", ErrInvalidResourceSpec, sessionID)
	}
	filterJSON, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true", LabelKind + "=" + KindService, LabelSession + "=" + sessionID}})
	var listed []idResp
	if code, err := c.doJSON(ctx, http.MethodGet, "/containers/json?all=true&filters="+url.QueryEscape(string(filterJSON)), nil, &listed); err != nil {
		return err
	} else if code != http.StatusOK {
		return fmt.Errorf("list service containers for session %q: HTTP %d", sessionID, code)
	}
	var errs []error
	for _, item := range listed {
		if item.ID == "" {
			continue
		}
		cur, found, err := c.inspectContainer(ctx, item.ID)
		if err != nil || !found || cur.Config.Labels[LabelManaged] != "true" || cur.Config.Labels[LabelKind] != KindService || cur.Config.Labels[LabelSession] != sessionID {
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if cur.State.Running {
			if err := c.stopContainer(ctx, cur.ID); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if err := c.deleteResource(ctx, fmt.Sprintf("/containers/%s?force=true&v=%t", url.PathEscape(cur.ID), len(cur.HostConfig.Mounts) == 0), "container", cur.ID); err != nil {
			errs = append(errs, err)
		}
	}
	if err := c.removeSessionPrivateNetworks(ctx, "", sessionID); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// CleanupOrphanSessionResources removes factory-managed KindService/KindCompose containers,
// KindSessionPrivate networks, and KindCompose volumes whose session label is not in activeSessionIDs.
// Persistent KindService volumes and login/cache/overlay volumes are always preserved.
func (c *EngineClient) CleanupOrphanSessionResources(ctx context.Context, activeSessionIDs map[string]bool) (removedContainers []string, removedNetworks []string, err error) {
	if err := c.checkReady(); err != nil {
		return nil, nil, err
	}
	var errs []error
	for _, kind := range []string{KindService, KindCompose} {
		filterJSON, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true", LabelKind + "=" + kind}})
		var listed []idResp
		code, err := c.doJSON(ctx, http.MethodGet, "/containers/json?all=true&filters="+url.QueryEscape(string(filterJSON)), nil, &listed)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if code != http.StatusOK {
			errs = append(errs, fmt.Errorf("list orphan %s containers: HTTP %d", kind, code))
			continue
		}
		for _, item := range listed {
			if item.ID == "" {
				continue
			}
			cur, found, err := c.inspectContainer(ctx, item.ID)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !found || cur.Config.Labels[LabelManaged] != "true" || cur.Config.Labels[LabelKind] != kind {
				continue
			}
			if sid := cur.Config.Labels[LabelSession]; sid != "" && activeSessionIDs[sid] {
				continue
			}
			if cur.State.Running {
				if err := c.stopContainer(ctx, cur.ID); err != nil {
					errs = append(errs, err)
					continue
				}
			}
			rmAnonVols := kind == KindCompose || len(cur.HostConfig.Mounts) == 0
			if err := c.deleteResource(ctx, fmt.Sprintf("/containers/%s?force=true&v=%t", url.PathEscape(cur.ID), rmAnonVols), "container", cur.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			removedContainers = append(removedContainers, cur.ID)
		}
	}

	netFilter, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true", LabelKind + "=" + KindSessionPrivate}})
	var nets []networkObj
	if code, err := c.doJSON(ctx, http.MethodGet, "/networks?filters="+url.QueryEscape(string(netFilter)), nil, &nets); err != nil {
		errs = append(errs, err)
	} else if code != http.StatusOK {
		errs = append(errs, fmt.Errorf("list orphan session private networks: HTTP %d", code))
	} else {
		for _, n := range nets {
			key := cmp.Or(n.ID, n.Name)
			if key == "" {
				continue
			}
			var cur networkObj
			code, err := c.doJSON(ctx, http.MethodGet, "/networks/"+url.PathEscape(key), nil, &cur)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if code == http.StatusNotFound || cur.Labels[LabelManaged] != "true" || cur.Labels[LabelKind] != KindSessionPrivate {
				if code != http.StatusOK && code != http.StatusNotFound {
					errs = append(errs, fmt.Errorf("inspect network %q: HTTP %d", key, code))
				}
				continue
			}
			if sid := cur.Labels[LabelSession]; sid != "" && activeSessionIDs[sid] {
				continue
			}
			netRef := cmp.Or(cur.ID, cur.Name)
			for cid := range cur.Containers {
				_, _ = c.doJSON(ctx, http.MethodPost, "/networks/"+url.PathEscape(netRef)+"/disconnect", map[string]any{"Container": cid, "Force": true}, nil)
			}
			netLabel := cmp.Or(cur.Name, key)
			if err := c.deleteResource(ctx, "/networks/"+url.PathEscape(netRef), "network", netLabel); err != nil {
				errs = append(errs, err)
				continue
			}
			removedNetworks = append(removedNetworks, netLabel)
		}
	}

	volFilter, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true", LabelKind + "=" + KindCompose}})
	var volResp struct{ Volumes []volumeObj }
	if code, err := c.doJSON(ctx, http.MethodGet, "/volumes?filters="+url.QueryEscape(string(volFilter)), nil, &volResp); err != nil {
		errs = append(errs, err)
	} else if code != http.StatusOK {
		errs = append(errs, fmt.Errorf("list orphan compose volumes: HTTP %d", code))
	} else {
		for _, v := range volResp.Volumes {
			if v.Name == "" || v.Labels[LabelManaged] != "true" || v.Labels[LabelKind] != KindCompose {
				continue
			}
			if sid := v.Labels[LabelSession]; sid != "" && activeSessionIDs[sid] {
				continue
			}
			if err := c.deleteResource(ctx, "/volumes/"+url.PathEscape(v.Name), "volume", v.Name); err != nil {
				errs = append(errs, err)
			}
		}
	}

	return removedContainers, removedNetworks, errors.Join(errs...)
}

func (c *EngineClient) removeSessionPrivateNetworks(ctx context.Context, clientID, sessionID string) error {
	labels := []string{LabelManaged + "=true", LabelKind + "=" + KindSessionPrivate, LabelSession + "=" + sessionID}
	if clientID != "" {
		labels = append(labels, LabelClient+"="+clientID)
	}
	netFilter, _ := json.Marshal(map[string][]string{"label": labels})
	var nets []networkObj
	if code, err := c.doJSON(ctx, http.MethodGet, "/networks?filters="+url.QueryEscape(string(netFilter)), nil, &nets); err != nil {
		return err
	} else if code != http.StatusOK {
		return fmt.Errorf("list session private networks for %q: HTTP %d", sessionID, code)
	}
	var errs []error
	for _, n := range nets {
		key := cmp.Or(n.ID, n.Name)
		if key == "" {
			continue
		}
		var cur networkObj
		code, err := c.doJSON(ctx, http.MethodGet, "/networks/"+url.PathEscape(key), nil, &cur)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if code == http.StatusNotFound || cur.Labels[LabelManaged] != "true" || cur.Labels[LabelKind] != KindSessionPrivate || cur.Labels[LabelSession] != sessionID || (clientID != "" && cur.Labels[LabelClient] != clientID) {
			if code != http.StatusOK && code != http.StatusNotFound {
				errs = append(errs, fmt.Errorf("inspect network %q: HTTP %d", key, code))
			}
			continue
		}
		netRef := cmp.Or(cur.ID, cur.Name)
		for cid := range cur.Containers {
			_, _ = c.doJSON(ctx, http.MethodPost, "/networks/"+url.PathEscape(netRef)+"/disconnect", map[string]any{"Container": cid, "Force": true}, nil)
		}
		if err := c.deleteResource(ctx, "/networks/"+url.PathEscape(netRef), "network", cmp.Or(cur.Name, key)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func normalizeAndValidateServiceSpec(spec ServiceContainerSpec) (ServiceContainerSpec, string, error) {
	if !clientIDRe.MatchString(spec.SessionID) || !clientIDRe.MatchString(spec.ClientID) || !serviceNameRe.MatchString(spec.Name) {
		return ServiceContainerSpec{}, "", fmt.Errorf("%w: invalid session/client/service name", ErrInvalidResourceSpec)
	}
	var defImage, defUser, dataDir string
	var defHealth []string
	switch spec.Kind {
	case ServicePostgres:
		defImage, defUser, dataDir = defaultServiceImagePostgres, defaultServiceUserPostgres, "/var/lib/postgresql/data"
		defHealth = []string{"pg_isready", "-h", "127.0.0.1", "-U", cmp.Or(spec.Env["POSTGRES_USER"], "postgres")}
	case ServiceMySQL:
		defImage, defUser, dataDir = defaultServiceImageMySQL, defaultServiceUserMySQL, "/var/lib/mysql"
		defHealth = []string{"mysqladmin", "ping", "-h", "127.0.0.1", "--silent"}
	default:
		return ServiceContainerSpec{}, "", fmt.Errorf("%w: unsupported service kind %q", ErrInvalidResourceSpec, spec.Kind)
	}
	spec.Image = cmp.Or(strings.TrimSpace(spec.Image), defImage)
	if hasControlOrSpace(spec.Image) {
		return ServiceContainerSpec{}, "", fmt.Errorf("%w: invalid image %q", ErrInvalidResourceSpec, spec.Image)
	}
	spec.User = cmp.Or(strings.TrimSpace(spec.User), defUser)
	if err := validateNonRootUser(spec.User); err != nil {
		return ServiceContainerSpec{}, "", err
	}
	spec.NetworkName = cmp.Or(strings.TrimSpace(spec.NetworkName), sessionServiceNetworkName(spec.ClientID, spec.SessionID))
	if !volumeNameRe.MatchString(spec.NetworkName) || strings.Contains(spec.NetworkName, "..") {
		return ServiceContainerSpec{}, "", fmt.Errorf("%w: invalid network name %q", ErrInvalidResourceSpec, spec.NetworkName)
	}
	spec.MemoryMB, spec.PIDs = cmp.Or(spec.MemoryMB, DefaultServiceMemoryMB), cmp.Or(spec.PIDs, defaultServicePIDs)
	if spec.MemoryMB < 6 || spec.MemoryMB > 1<<20 || spec.PIDs < 0 {
		return ServiceContainerSpec{}, "", fmt.Errorf("%w: memory/PID limits out of bounds", ErrInvalidResourceSpec)
	}
	if spec.CPUs == 0 {
		spec.CPUs = defaultServiceCPUs
	}
	if math.IsNaN(spec.CPUs) || math.IsInf(spec.CPUs, 0) || spec.CPUs < 0.01 || spec.CPUs > 1024 || int64(math.Round(spec.CPUs*1e9)) <= 0 {
		return ServiceContainerSpec{}, "", fmt.Errorf("%w: CPU limit %v out of bounds [0.01, 1024]", ErrInvalidResourceSpec, spec.CPUs)
	}
	for k, v := range spec.Env {
		if !envKeyRe.MatchString(k) || strings.ContainsAny(v, "\x00\r\n") {
			return ServiceContainerSpec{}, "", fmt.Errorf("%w: invalid env %q", ErrInvalidResourceSpec, k)
		}
	}
	if spec.HealthcheckCmd == nil {
		spec.HealthcheckCmd = defHealth
	}
	for _, arg := range spec.HealthcheckCmd {
		if arg == "" || strings.ContainsRune(arg, '\x00') {
			return ServiceContainerSpec{}, "", fmt.Errorf("%w: invalid healthcheck command argument", ErrInvalidResourceSpec)
		}
	}
	if spec.HealthTimeout <= 0 {
		spec.HealthTimeout = defaultServiceHealthTimeout
	}
	return spec, dataDir, nil
}
