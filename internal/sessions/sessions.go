package sessions

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

const DefaultMaxConcurrentSessions = 8

type State string

const StateRunning, StateStopped, StateLost State = "running", "stopped", "lost"

var ErrInvalidRequest, ErrClientBroken, ErrWriteLockHeld, ErrMaxSessionsReached, ErrInsufficientMemory, ErrSessionNotFound, ErrSessionNotLost = errors.New("invalid session request"), errors.New("client profile is broken"), errors.New("write lock already held on folder"), errors.New("max concurrent sessions reached"), errors.New("insufficient engine memory"), errors.New("session not found"), errors.New("session is not lost")

// Runtime defines the narrow container-runtime boundary required by sessions.Manager.
// Satisfied by *runtime.EngineClient without internal/sessions touching Docker Engine APIs.
type Runtime interface {
	EnsureClientResources(ctx context.Context, spec runtime.ClientResourceSpec) (runtime.ClientResources, error)
	EnsureEgressProxy(ctx context.Context, spec runtime.EgressProxySpec) (string, error)
	ConfigureEgressClient(ctx context.Context, proxyName, clientID, networkName string, allowlist []string) (runtime.EgressClientEndpoint, error)
	StartSessionContainer(ctx context.Context, spec runtime.SessionContainerSpec) (runtime.SessionContainerInfo, error)
	StopSessionContainer(ctx context.Context, containerID string) error
	ListSessionContainers(ctx context.Context) ([]runtime.SessionContainerInfo, error)
	EngineMemorySnapshot(ctx context.Context) (runtime.MemorySnapshot, error)
}

var _ Runtime = (*runtime.EngineClient)(nil)

// HostPortEgressRuntime configures egress allowlists including host_ports forwarding.
type HostPortEgressRuntime interface {
	ConfigureEgressClientWithHostPorts(ctx context.Context, proxyName, clientID, networkName string, allowlist []string, hostPorts []int) (runtime.EgressClientEndpoint, error)
}

// ServiceRuntime manages per-session service containers on a private network (T-20).
type ServiceRuntime interface {
	StartServiceContainer(ctx context.Context, spec runtime.ServiceContainerSpec) (runtime.ServiceContainerInfo, error)
	StopSessionServices(ctx context.Context, sessionID string) error
	ConnectSessionServiceNetwork(ctx context.Context, sessionContainerID, clientID, sessionID string) error
}

// ComposeRuntime manages per-session Docker Compose stacks (T-25).
type ComposeRuntime interface {
	StartComposeStack(ctx context.Context, spec runtime.ComposeStackSpec) (runtime.ComposeStackInfo, error)
	StopComposeStack(ctx context.Context, clientID, sessionID string) error
}

// PostCreateRuntime runs devcontainer postCreateCommand strictly inside a managed session container.
type PostCreateRuntime interface {
	RunPostCreateCommand(ctx context.Context, containerID string, cmd []string) (runtime.ExecResult, error)
}

// ExecRuntime runs a command strictly inside a managed session container.
type ExecRuntime interface {
	ExecContainer(ctx context.Context, containerID string, cmd []string) (runtime.ExecResult, error)
}

// ExecResult mirrors runtime.ExecResult so callers outside sessions do not import runtime.
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// GitBroker manages per-session host-side git broker Unix sockets and tokens.
type GitBroker interface {
	StartSession(ctx context.Context, spec gitbroker.SessionSpec) (gitbroker.SessionEndpoint, error)
	StopSession(sessionID string) error
}

// TerminalAttacher attaches and detaches session TTY streams.
type TerminalAttacher interface {
	Attach(ctx context.Context, sessionID, containerID string) error
	Detach(sessionID string) error
}

type Options struct {
	MaxConcurrentSessions                      int
	EgressProxyImage, EgressProxyName, DataDir string
	Audit                                      *audit.Store
	Secrets                                    clients.SecretStore
	Broker                                     GitBroker
	Terminals                                  TerminalAttacher
	Snapshots                                  *SnapshotManager
	Now                                        func() time.Time
	OnSharedAccountWarning                     func(context.Context, SharedAccountWarning)
}

type StartRequest struct {
	ClientID          string
	Harness           clients.Harness
	TicketID          string
	TicketBranch      string
	Image             string
	WorkDir           string // Optional path relative to client root (empty = client root).
	ReadOnly          bool
	StartCompose      bool
	PostCreateCommand []string
	Env               map[string]string
	Cmd               []string
	Tty               bool
	OpenStdin         bool
}

type Session struct {
	ID               string          `json:"id"`
	ClientID         string          `json:"client_id"`
	Harness          clients.Harness `json:"harness"`
	TicketID         string          `json:"ticket_id,omitempty"`
	Image            string          `json:"image"`
	ContainerID      string          `json:"container_id"`
	ContainerName    string          `json:"container_name"`
	NetworkName      string          `json:"network_name"`
	ProxyListenAddr  string          `json:"proxy_listen_addr"`
	HostWorkDir      string          `json:"host_work_dir"`
	ContainerWorkDir string          `json:"container_work_dir"`
	ReadOnly         bool            `json:"read_only"`
	State            State           `json:"state"`
	StartedAt        time.Time       `json:"started_at"`
	StoppedAt        time.Time       `json:"stopped_at,omitempty"`
}

type Manager struct {
	store                             *clients.Store
	rt                                Runtime
	db                                *sql.DB
	audit                             *audit.Store
	secrets                           clients.SecretStore
	broker                            GitBroker
	terminals                         TerminalAttacher
	snapshots                         *SnapshotManager
	maxSessions, inFlight             int
	egressProxyImage, egressProxyName string
	now                               func() time.Time
	onSharedAccountWarning            func(context.Context, SharedAccountWarning)
	seq                               atomic.Uint64
	mu                                sync.Mutex
	sessions                          map[string]Session
	liveInProcess                     map[string]bool
	writeLocks                        map[string]string // canonical hostWorkDir -> sessionID
	egressClientLocks                 map[string]*sync.Mutex
	activeBrokerPorts                 map[string]map[string]int
	reservedMemBytes                  int64
}

func NewManager(store *clients.Store, rt Runtime, opts Options) (*Manager, error) {
	if store == nil || rt == nil {
		return nil, fmt.Errorf("%w: store and runtime are required", ErrInvalidRequest)
	}
	if opts.MaxConcurrentSessions < 0 {
		return nil, fmt.Errorf("%w: max concurrent sessions must be >= 0", ErrInvalidRequest)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	m := &Manager{
		store: store, rt: rt, audit: opts.Audit, secrets: opts.Secrets,
		broker: opts.Broker, terminals: opts.Terminals, snapshots: opts.Snapshots, onSharedAccountWarning: opts.OnSharedAccountWarning,
		maxSessions:      cmp.Or(opts.MaxConcurrentSessions, DefaultMaxConcurrentSessions),
		egressProxyImage: cmp.Or(strings.TrimSpace(opts.EgressProxyImage), "acf-factory-egress:local"),
		egressProxyName:  cmp.Or(strings.TrimSpace(opts.EgressProxyName), runtime.EgressProxyContainerName),
		now:              opts.Now, sessions: make(map[string]Session), liveInProcess: make(map[string]bool), writeLocks: make(map[string]string),
		egressClientLocks: make(map[string]*sync.Mutex), activeBrokerPorts: make(map[string]map[string]int),
	}
	if err := m.initStore(opts.DataDir); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) Start(ctx context.Context, req StartRequest) (Session, error) {
	clientID := strings.TrimSpace(req.ClientID)
	if clientID == "" {
		return Session{}, fmt.Errorf("%w: client_id is required", ErrInvalidRequest)
	}
	rec, err := m.store.Get(clientID)
	if err != nil {
		return Session{}, err
	}
	if rec.Broken {
		return Session{}, fmt.Errorf("%w: client %q: %s", ErrClientBroken, rec.Profile.ID, rec.BrokenReason)
	}

	harness, loginVol, image, err := resolveProfileInputs(rec.Profile, req)
	if err != nil {
		return Session{}, err
	}
	canonicalRoot, hostWorkDir, containerWorkDir, err := resolveWorkDir(rec.Profile.Root, req.WorkDir)
	if err != nil {
		return Session{}, err
	}
	if rec.Profile.Limits.MemoryMB <= 0 {
		return Session{}, fmt.Errorf("%w: client %q has invalid memory limit %d MB", ErrInvalidRequest, rec.Profile.ID, rec.Profile.Limits.MemoryMB)
	}
	reqMemBytes := int64(rec.Profile.Limits.MemoryMB) * 1024 * 1024
	sessionID, otherInFlightMem, err := m.reserveStart(hostWorkDir, req.ReadOnly, reqMemBytes)
	if err != nil {
		return Session{}, err
	}
	committed := false
	defer func() {
		if !committed {
			m.releaseReservation(sessionID, hostWorkDir, req.ReadOnly, reqMemBytes)
		}
	}()
	secretEnv, err := clients.ResolveSecrets(ctx, m.secrets, rec.Profile.ID, rec.Profile.SecretNames)
	if err != nil {
		return Session{}, err
	}
	snap, err := m.rt.EngineMemorySnapshot(ctx)
	if err != nil {
		return Session{}, err
	}
	effectiveAvail := max(0, snap.AvailableBytes-otherInFlightMem)
	if reqMemBytes > effectiveAvail {
		return Session{}, fmt.Errorf("%w: requested %d MB exceeds available engine memory %d MB (%d bytes)", ErrInsufficientMemory, rec.Profile.Limits.MemoryMB, effectiveAvail/(1024*1024), effectiveAvail)
	}
	loginVols := make(map[string]string, len(rec.Profile.LoginVolumes))
	for k, v := range rec.Profile.LoginVolumes {
		loginVols[string(k)] = v
	}
	res, err := m.rt.EnsureClientResources(ctx, runtime.ClientResourceSpec{ClientID: rec.Profile.ID, LoginVolumes: loginVols})
	if err != nil {
		return Session{}, err
	}
	if _, err := m.rt.EnsureEgressProxy(ctx, runtime.EgressProxySpec{Image: m.egressProxyImage, ContainerName: m.egressProxyName}); err != nil {
		return Session{}, err
	}
	hostPorts := rec.Profile.Dependencies.HostPorts
	ticketID := strings.TrimSpace(req.TicketID)
	isPlainFolder := isPlainFolderProject(rec.Profile, canonicalRoot, hostWorkDir)
	var brokerSock, brokerTok string
	var brokerTCPPort int
	brokerStarted := false
	if m.broker != nil && !isPlainFolder {
		bep, bErr := m.broker.StartSession(ctx, gitbroker.SessionSpec{
			SessionID:             sessionID,
			ClientID:              rec.Profile.ID,
			ClientRoot:            canonicalRoot,
			ContainerWorkDir:      "/work",
			SSHHostAlias:          rec.Profile.GitPolicy.SSHHostAlias,
			GHConfigDir:           rec.Profile.GitPolicy.GHConfigDir,
			TicketBranch:          strings.TrimSpace(req.TicketBranch),
			AutoApproveTicketPush: rec.Profile.GitPolicy.AutoApproveTicketPush,
			AllowComposeActions:   req.StartCompose,
			RequireBlindReview:    rec.Profile.GitPolicy.BlindReviewRequired(),
		})
		if bErr != nil {
			return Session{}, bErr
		}
		brokerStarted = true
		brokerSock, brokerTok, brokerTCPPort = bep.SocketPath, bep.Token, bep.TCPPort
		if brokerTCPPort > 0 {
			m.registerBrokerPort(rec.Profile.ID, sessionID, brokerTCPPort)
		}
		defer func() {
			if !committed && brokerStarted {
				_ = m.broker.StopSession(sessionID)
				if brokerTCPPort > 0 && m.unregisterBrokerPort(rec.Profile.ID, sessionID) {
					_, _ = m.configureClientEgress(context.Background(), rec.Profile, res.NetworkName)
				}
			}
		}()
	}
	ep, err := m.configureClientEgress(ctx, rec.Profile, res.NetworkName)
	if err != nil {
		return Session{}, err
	}
	proxyEnv, err := egress.ClientProxyEnv(ep.ListenAddr)
	if err != nil {
		return Session{}, err
	}
	env := make(map[string]string, len(req.Env)+len(secretEnv)+len(proxyEnv)+1)
	for k, v := range req.Env {
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "ACF_EGRESS_PROXY", "ACF_HOST_PORTS", "ACF_PORT_FORWARDS",
			"ACF_GIT_BROKER_SOCK", "ACF_GIT_BROKER_ADDR", "ACF_GIT_BROKER_SESSION", "ACF_GIT_BROKER_TOKEN":
		default:
			env[k] = v
		}
	}
	for k, v := range secretEnv {
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "ACF_EGRESS_PROXY", "ACF_HOST_PORTS", "ACF_PORT_FORWARDS",
			"ACF_GIT_BROKER_SOCK", "ACF_GIT_BROKER_ADDR", "ACF_GIT_BROKER_SESSION", "ACF_GIT_BROKER_TOKEN":
		default:
			env[k] = v
		}
	}
	maps.Copy(env, proxyEnv)
	if len(hostPorts) > 0 {
		parts := make([]string, len(hostPorts))
		for i, p := range hostPorts {
			parts[i] = strconv.Itoa(p)
		}
		env["ACF_HOST_PORTS"] = strings.Join(parts, ",")
	}
	if isPlainFolder && !req.ReadOnly && m.snapshots != nil {
		rel, rErr := filepath.Rel(canonicalRoot, hostWorkDir)
		if rErr != nil {
			return Session{}, rErr
		}
		if _, sErr := m.snapshots.CaptureSnapshot(ctx, SnapshotRequest{
			ClientID: rec.Profile.ID, ProjectPath: filepath.ToSlash(rel), SessionID: sessionID, Kind: "start",
		}); sErr != nil {
			return Session{}, fmt.Errorf("capture plain-folder start snapshot: %w", sErr)
		}
	}

	servicesStarted := false
	if len(rec.Profile.Dependencies.Services) > 0 {
		if svcRT, ok := m.rt.(ServiceRuntime); ok {
			for _, svc := range rec.Profile.Dependencies.Services {
				kind, okKind := inferServiceKind(svc)
				if !okKind {
					return Session{}, fmt.Errorf("%w: unsupported service %q (%s)", ErrInvalidRequest, svc.Name, svc.Image)
				}
				memMB := cmp.Or(svc.MemoryMB, rec.Profile.Limits.ServiceMemoryMB, runtime.DefaultServiceMemoryMB)
				if _, sErr := svcRT.StartServiceContainer(ctx, runtime.ServiceContainerSpec{
					SessionID:   sessionID,
					ClientID:    rec.Profile.ID,
					Name:        svc.Name,
					Kind:        kind,
					Image:       svc.Image,
					MemoryMB:    memMB,
					PersistData: svc.PersistData,
				}); sErr != nil {
					_ = svcRT.StopSessionServices(context.Background(), sessionID)
					return Session{}, sErr
				}
				servicesStarted = true
			}
			defer func() {
				if !committed && servicesStarted {
					_ = svcRT.StopSessionServices(context.Background(), sessionID)
				}
			}()
		}
	}

	composeStarted := false
	if req.StartCompose {
		if cmpRT, ok := m.rt.(ComposeRuntime); ok {
			if _, cErr := cmpRT.StartComposeStack(ctx, runtime.ComposeStackSpec{
				ClientID:         rec.Profile.ID,
				SessionID:        sessionID,
				ClientRoot:       canonicalRoot,
				RepoDir:          hostWorkDir,
				AllowedHostPorts: hostPorts,
				MemoryMB:         cmp.Or(rec.Profile.Limits.ServiceMemoryMB, runtime.DefaultServiceMemoryMB),
			}); cErr != nil {
				return Session{}, cErr
			}
			composeStarted = true
			defer func() {
				if !committed && composeStarted {
					_ = cmpRT.StopComposeStack(context.Background(), rec.Profile.ID, sessionID)
				}
			}()
		}
	}

	startSock := brokerSock
	if brokerTCPPort > 0 {
		startSock = ""
	}
	info, err := m.rt.StartSessionContainer(ctx, runtime.SessionContainerSpec{
		SessionID: sessionID, ClientID: rec.Profile.ID, Harness: string(harness), TicketID: ticketID,
		Image: image, ClientRoot: canonicalRoot, WorkDir: containerWorkDir, ReadOnlyWork: req.ReadOnly,
		NetworkName: res.NetworkName, LoginVolume: loginVol, CacheVolume: res.CacheVolume,
		BrokerSocketPath: startSock, BrokerTCPPort: brokerTCPPort, BrokerToken: brokerTok,
		Limits: runtime.SessionLimits{MemoryMB: rec.Profile.Limits.MemoryMB, CPUs: rec.Profile.Limits.CPUs, PIDs: rec.Profile.Limits.PIDs},
		Env:    env, Cmd: slices.Clone(req.Cmd), Tty: req.Tty, OpenStdin: req.OpenStdin,
	})
	if err != nil {
		return Session{}, err
	}
	if servicesStarted || composeStarted {
		if svcRT, ok := m.rt.(ServiceRuntime); ok {
			if cErr := svcRT.ConnectSessionServiceNetwork(ctx, info.ID, rec.Profile.ID, sessionID); cErr != nil {
				_ = m.rt.StopSessionContainer(context.Background(), info.ID)
				return Session{}, cErr
			}
		}
	}
	if len(req.PostCreateCommand) > 0 {
		if pcRT, ok := m.rt.(PostCreateRuntime); ok {
			if resPC, pcErr := pcRT.RunPostCreateCommand(ctx, info.ID, req.PostCreateCommand); pcErr != nil || resPC.ExitCode != 0 {
				_ = m.rt.StopSessionContainer(context.Background(), info.ID)
				return Session{}, fmt.Errorf("postCreateCommand failed (exit %d): %v", resPC.ExitCode, pcErr)
			}
		}
	}
	if m.terminals != nil && req.Tty {
		if aErr := m.terminals.Attach(ctx, sessionID, info.ID); aErr != nil {
			_ = m.rt.StopSessionContainer(context.Background(), info.ID)
			return Session{}, aErr
		}
		defer func() {
			if !committed {
				_ = m.terminals.Detach(sessionID)
			}
		}()
	}
	sess := Session{
		ID: sessionID, ClientID: rec.Profile.ID, Harness: harness, TicketID: ticketID, Image: image,
		ContainerID: info.ID, ContainerName: info.Name, NetworkName: res.NetworkName, ProxyListenAddr: ep.ListenAddr,
		HostWorkDir: hostWorkDir, ContainerWorkDir: containerWorkDir, ReadOnly: req.ReadOnly, State: StateRunning, StartedAt: m.now().UTC(),
	}
	if err := m.persistSession(sess); err != nil {
		_ = m.rt.StopSessionContainer(context.Background(), info.ID)
		return Session{}, err
	}
	m.mu.Lock()
	m.inFlight--
	m.reservedMemBytes -= reqMemBytes
	m.sessions[sessionID] = sess
	m.liveInProcess[sessionID] = true
	m.mu.Unlock()
	committed = true
	if m.audit != nil {
		_, _ = m.audit.Append(ctx, audit.Event{
			Kind:      audit.KindSessionStart,
			ClientID:  sess.ClientID,
			SessionID: sess.ID,
			Actor:     "factory",
			Summary:   fmt.Sprintf("started %s session %s", sess.Harness, sess.ID),
			Details: map[string]any{
				"harness":      string(sess.Harness),
				"ticket_id":    sess.TicketID,
				"work_dir":     sess.HostWorkDir,
				"read_only":    sess.ReadOnly,
				"secret_names": rec.Profile.SecretNames,
			},
		})
	}
	return sess, nil
}

func mergeAllowlist(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	seen := make(map[string]bool, len(base)+len(extra))
	for _, list := range [][]string{base, extra} {
		for _, item := range list {
			t := strings.TrimSpace(item)
			if t != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	return out
}

func inferServiceKind(svc clients.ServiceSpec) (runtime.ServiceKind, bool) {
	s := strings.ToLower(svc.Name + " " + svc.Image)
	switch {
	case strings.Contains(s, "postgres") || strings.Contains(s, "pg"):
		return runtime.ServicePostgres, true
	case strings.Contains(s, "mysql") || strings.Contains(s, "mariadb"):
		return runtime.ServiceMySQL, true
	default:
		return "", false
	}
}

func (m *Manager) Stop(ctx context.Context, sessionID string) error {
	m.mu.Lock()
	sess, ok := m.sessions[sessionID]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
	}
	if sess.State == StateStopped {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	if m.terminals != nil {
		_ = m.terminals.Detach(sessionID)
	}
	if m.broker != nil {
		_ = m.broker.StopSession(sessionID)
	}
	stopErr := m.rt.StopSessionContainer(ctx, sess.ContainerID)
	if svcRT, ok := m.rt.(ServiceRuntime); ok {
		if err := svcRT.StopSessionServices(ctx, sessionID); err != nil {
			stopErr = errors.Join(stopErr, err)
		}
	}
	if cmpRT, ok := m.rt.(ComposeRuntime); ok {
		if err := cmpRT.StopComposeStack(ctx, sess.ClientID, sessionID); err != nil {
			stopErr = errors.Join(stopErr, err)
		}
	}
	if stopErr != nil {
		return stopErr
	}
	m.mu.Lock()
	cur := m.sessions[sessionID]
	if cur.State != StateStopped {
		cur.State = StateStopped
		cur.StoppedAt = m.now().UTC()
		m.sessions[sessionID] = cur
	}
	delete(m.liveInProcess, sessionID)
	brokerPortRemoved := m.unregisterBrokerPortLocked(cur.ClientID, sessionID)
	if key := lockKey(cur.HostWorkDir); !cur.ReadOnly && m.writeLocks[key] == sessionID {
		delete(m.writeLocks, key)
	}
	m.mu.Unlock()
	if err := m.persistSession(cur); err != nil {
		return err
	}
	if m.audit != nil {
		_, _ = m.audit.Append(ctx, audit.Event{
			Kind:      audit.KindSessionStop,
			ClientID:  cur.ClientID,
			SessionID: cur.ID,
			Actor:     "factory",
			Summary:   fmt.Sprintf("stopped %s session %s", cur.Harness, cur.ID),
			Details: map[string]any{
				"harness":   string(cur.Harness),
				"ticket_id": cur.TicketID,
			},
		})
	}
	if brokerPortRemoved {
		if err := m.resyncClientEgress(ctx, cur.ClientID, cur.NetworkName); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) Get(sessionID string) (Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[sessionID]
	if !ok {
		return Session{}, fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
	}
	return sess, nil
}

// ExecInSession executes cmd strictly inside a running session's container.
func (m *Manager) ExecInSession(ctx context.Context, sessionID string, cmd []string) (ExecResult, error) {
	if len(cmd) == 0 {
		return ExecResult{}, fmt.Errorf("%w: empty command", ErrInvalidRequest)
	}
	sess, err := m.Get(sessionID)
	if err != nil {
		return ExecResult{}, err
	}
	if sess.State != StateRunning {
		return ExecResult{}, fmt.Errorf("%w: session %s is not running (%s)", ErrInvalidRequest, sessionID, sess.State)
	}
	execRT, ok := m.rt.(ExecRuntime)
	if !ok {
		return ExecResult{}, fmt.Errorf("%w: runtime does not support container exec", ErrInvalidRequest)
	}
	res, err := execRT.ExecContainer(ctx, sess.ContainerID, cmd)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{Stdout: res.Stdout, Stderr: res.Stderr, ExitCode: res.ExitCode}, nil
}

// IsWriteLocked reports whether a writing session currently holds hostWorkDir.
func (m *Manager) IsWriteLocked(hostWorkDir string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, held := m.writeLocks[lockKey(hostWorkDir)]
	return held
}

// isPlainFolderProject returns true when the project (or a subdirectory of it) is configured
// as plain-folder AND has not been initialized as a git repo yet (automatic upgrade when .git appears).
func isPlainFolderProject(p clients.Profile, canonRoot, hostWorkDir string) bool {
	if IsGitRepo(hostWorkDir) {
		return false
	}
	rel, err := filepath.Rel(canonRoot, hostWorkDir)
	if err != nil {
		return false
	}
	norm := filepath.ToSlash(filepath.Clean(rel))
	for _, pr := range p.Projects {
		if pr.Kind != clients.ProjectPlainFolder {
			continue
		}
		prNorm := filepath.ToSlash(filepath.Clean(pr.Path))
		if norm == prNorm || prNorm == "." || strings.HasPrefix(norm, prNorm+"/") {
			if IsGitRepo(filepath.Join(canonRoot, filepath.FromSlash(prNorm))) {
				return false
			}
			return true
		}
	}
	return false
}

func (m *Manager) List() []Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Session) int { return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.ID, b.ID)) })
	return out
}

func (m *Manager) CloseAll(ctx context.Context) error {
	m.mu.Lock()
	running := m.runningIDsLocked()
	m.mu.Unlock()
	var errs []error
	for _, id := range running {
		errs = append(errs, m.Stop(ctx, id))
	}
	return errors.Join(errs...)
}

func (m *Manager) runningIDsLocked() []string {
	var ids []string
	for id, s := range m.sessions {
		if s.State == StateRunning {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (m *Manager) reserveStart(hostWorkDir string, readOnly bool, reqMemBytes int64) (string, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	runningIDs := m.runningIDsLocked()
	if len(runningIDs)+m.inFlight >= m.maxSessions {
		return "", 0, fmt.Errorf("%w: %d/%d sessions active (running: [%s])", ErrMaxSessionsReached, len(runningIDs)+m.inFlight, m.maxSessions, strings.Join(runningIDs, ", "))
	}
	key := lockKey(hostWorkDir)
	if !readOnly {
		if holder, held := m.writeLocks[key]; held {
			return "", 0, fmt.Errorf("%w: %q held by session %s", ErrWriteLockHeld, hostWorkDir, holder)
		}
	}
	var sessionID string
	for {
		sessionID = fmt.Sprintf("sess-%d-%d", m.now().UnixNano(), m.seq.Add(1))
		if _, exists := m.sessions[sessionID]; !exists {
			break
		}
	}
	if !readOnly {
		m.writeLocks[key] = sessionID
	}
	otherInFlight := m.reservedMemBytes
	m.inFlight++
	m.reservedMemBytes += reqMemBytes
	return sessionID, otherInFlight, nil
}

func (m *Manager) lockClientEgress(clientID string) func() {
	m.mu.Lock()
	l := m.egressClientLocks[clientID]
	if l == nil {
		l = &sync.Mutex{}
		m.egressClientLocks[clientID] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (m *Manager) configureClientEgress(ctx context.Context, profile clients.Profile, networkName string) (runtime.EgressClientEndpoint, error) {
	unlock := m.lockClientEgress(profile.ID)
	defer unlock()
	effectiveAllowlist := mergeAllowlist(profile.Allowlist, profile.Dependencies.ExternalTCP)
	egressHostPorts := slices.Clone(profile.Dependencies.HostPorts)
	for _, p := range m.activeBrokerPortsForClient(profile.ID) {
		if !slices.Contains(egressHostPorts, p) {
			egressHostPorts = append(egressHostPorts, p)
		}
	}
	if len(egressHostPorts) > 0 {
		hpRT, ok := m.rt.(HostPortEgressRuntime)
		if !ok {
			return runtime.EgressClientEndpoint{}, fmt.Errorf("%w: runtime does not support host_ports egress configuration", ErrInvalidRequest)
		}
		return hpRT.ConfigureEgressClientWithHostPorts(ctx, m.egressProxyName, profile.ID, networkName, effectiveAllowlist, egressHostPorts)
	}
	return m.rt.ConfigureEgressClient(ctx, m.egressProxyName, profile.ID, networkName, effectiveAllowlist)
}

func (m *Manager) resyncClientEgress(ctx context.Context, clientID, networkName string) error {
	if strings.TrimSpace(networkName) == "" {
		return nil
	}
	rec, err := m.store.Get(clientID)
	if err != nil {
		return err
	}
	if rec.Broken {
		return fmt.Errorf("%w: client %q: %s", ErrClientBroken, rec.Profile.ID, rec.BrokenReason)
	}
	_, err = m.configureClientEgress(ctx, rec.Profile, networkName)
	return err
}

func (m *Manager) registerBrokerPort(clientID, sessionID string, port int) {
	if port <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeBrokerPorts[clientID] == nil {
		m.activeBrokerPorts[clientID] = make(map[string]int)
	}
	m.activeBrokerPorts[clientID][sessionID] = port
}

func (m *Manager) unregisterBrokerPort(clientID, sessionID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.unregisterBrokerPortLocked(clientID, sessionID)
}

func (m *Manager) unregisterBrokerPortLocked(clientID, sessionID string) bool {
	ports := m.activeBrokerPorts[clientID]
	if ports == nil {
		return false
	}
	port, exists := ports[sessionID]
	if !exists {
		return false
	}
	delete(ports, sessionID)
	if len(ports) == 0 {
		delete(m.activeBrokerPorts, clientID)
		return true
	}
	for _, p := range ports {
		if p == port {
			return false
		}
	}
	return true
}

func (m *Manager) activeBrokerPortsForClient(clientID string) []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	ports := m.activeBrokerPorts[clientID]
	if len(ports) == 0 {
		return nil
	}
	out := make([]int, 0, len(ports))
	for _, p := range ports {
		if p > 0 && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func (m *Manager) releaseReservation(sessionID, hostWorkDir string, readOnly bool, reqMemBytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inFlight--
	m.reservedMemBytes -= reqMemBytes
	if key := lockKey(hostWorkDir); !readOnly && m.writeLocks[key] == sessionID {
		delete(m.writeLocks, key)
	}
}

func lockKey(p string) string {
	if goruntime.GOOS == "darwin" {
		return strings.ToLower(filepath.Clean(p))
	}
	return filepath.Clean(p)
}

func resolveProfileInputs(p clients.Profile, req StartRequest) (clients.Harness, string, string, error) {
	harness := cmp.Or(clients.Harness(strings.TrimSpace(string(req.Harness))), p.DefaultHarness)
	if harness != clients.HarnessClaude && harness != clients.HarnessAgy {
		return "", "", "", fmt.Errorf("%w: unsupported harness %q", ErrInvalidRequest, harness)
	}
	loginVol := strings.TrimSpace(p.LoginVolumes[harness])
	if loginVol == "" {
		return "", "", "", fmt.Errorf("%w: client %q has no login volume for harness %q", ErrInvalidRequest, p.ID, harness)
	}
	image := cmp.Or(strings.TrimSpace(req.Image), strings.TrimSpace(p.DefaultBaseImage))
	if image == "" {
		return "", "", "", fmt.Errorf("%w: image is required (no request image or profile default_base_image)", ErrInvalidRequest)
	}
	return harness, loginVol, image, nil
}

func resolveWorkDir(root, relWorkDir string) (canonicalRoot, hostWorkDir, containerWorkDir string, err error) {
	canonicalRoot, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: invalid client root %q: %v", ErrInvalidRequest, root, err)
	}
	info, err := os.Stat(canonicalRoot)
	if err != nil || !info.IsDir() {
		return "", "", "", fmt.Errorf("%w: client root %q is not a directory", ErrInvalidRequest, root)
	}
	raw := strings.TrimSpace(relWorkDir)
	if raw == "" || raw == "." {
		return canonicalRoot, canonicalRoot, "/work", nil
	}
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") || strings.ContainsRune(raw, 0) {
		return "", "", "", fmt.Errorf("%w: workdir %q must be relative to client root", ErrInvalidRequest, relWorkDir)
	}
	if slices.Contains(strings.Split(filepath.ToSlash(raw), "/"), "..") {
		return "", "", "", fmt.Errorf("%w: workdir %q must not contain '..'", ErrInvalidRequest, relWorkDir)
	}
	candidate := filepath.Join(canonicalRoot, raw)
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: workdir %q: %v", ErrInvalidRequest, relWorkDir, err)
	}
	wInfo, err := os.Stat(resolved)
	if err != nil || !wInfo.IsDir() {
		return "", "", "", fmt.Errorf("%w: workdir %q is not a directory", ErrInvalidRequest, relWorkDir)
	}
	rel, err := filepath.Rel(canonicalRoot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", "", fmt.Errorf("%w: workdir %q escapes client root", ErrInvalidRequest, relWorkDir)
	}
	if rel == "." {
		return canonicalRoot, resolved, "/work", nil
	}
	return canonicalRoot, resolved, path.Join("/work", filepath.ToSlash(rel)), nil
}
