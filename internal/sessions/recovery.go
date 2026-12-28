package sessions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
	_ "modernc.org/sqlite"
)

const sessionsSchemaSQL = `
CREATE TABLE IF NOT EXISTS sessions (
	id                 TEXT PRIMARY KEY,
	client_id          TEXT NOT NULL,
	harness            TEXT NOT NULL,
	ticket_id          TEXT NOT NULL DEFAULT '',
	image              TEXT NOT NULL,
	container_id       TEXT NOT NULL,
	container_name     TEXT NOT NULL,
	network_name       TEXT NOT NULL,
	proxy_listen_addr  TEXT NOT NULL,
	host_work_dir      TEXT NOT NULL,
	container_work_dir TEXT NOT NULL,
	read_only          INTEGER NOT NULL DEFAULT 0,
	state              TEXT NOT NULL,
	started_at         TEXT NOT NULL,
	stopped_at         TEXT NOT NULL DEFAULT ''
);`

// OrphanResourceCleaner cleans up orphaned service/compose containers, private networks,
// and compose volumes for sessions that are no longer live.
type OrphanResourceCleaner interface {
	CleanupOrphanSessionResources(ctx context.Context, activeSessionIDs map[string]bool) (removedContainers []string, removedNetworks []string, err error)
}

var _ OrphanResourceCleaner = (*runtime.EngineClient)(nil)

// RecoveryReport summarizes orphaned containers/networks removed and interrupted sessions marked lost.
type RecoveryReport struct {
	RemovedContainers []string `json:"removed_containers,omitempty"`
	RemovedNetworks   []string `json:"removed_networks,omitempty"`
	LostSessions      []string `json:"lost_sessions,omitempty"`
}

// Close closes the session state database if configured.
func (m *Manager) Close() error {
	if m == nil || m.db == nil {
		return nil
	}
	return m.db.Close()
}

func (m *Manager) initStore(dataDir string) error {
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	cleanDir := filepath.Clean(dataDir)
	if err := os.MkdirAll(cleanDir, 0o700); err != nil {
		return fmt.Errorf("create data directory %q: %w", cleanDir, err)
	}
	if err := os.Chmod(cleanDir, 0o700); err != nil {
		return fmt.Errorf("chmod data directory %q: %w", cleanDir, err)
	}
	dbPath := filepath.Join(cleanDir, audit.DBFileName)
	if info, err := os.Lstat(dbPath); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("db path %q must be a regular file", dbPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat db file %q: %w", dbPath, err)
	}
	f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("ensure db file %q: %w", dbPath, err)
	}
	_ = f.Close()
	if err := os.Chmod(dbPath, 0o600); err != nil {
		return fmt.Errorf("chmod db file %q: %w", dbPath, err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA busy_timeout=5000;",
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return fmt.Errorf("apply %q: %w", pragma, err)
		}
	}
	if _, err := db.Exec(sessionsSchemaSQL); err != nil {
		_ = db.Close()
		return fmt.Errorf("migrate sessions schema: %w", err)
	}
	m.db = db
	if err := m.loadSessions(); err != nil {
		_ = db.Close()
		m.db = nil
		return err
	}
	return nil
}

func (m *Manager) loadSessions() error {
	rows, err := m.db.Query(`
		SELECT id, client_id, harness, ticket_id, image, container_id, container_name,
		       network_name, proxy_listen_addr, host_work_dir, container_work_dir,
		       read_only, state, started_at, stopped_at
		FROM sessions`)
	if err != nil {
		return fmt.Errorf("load sessions: %w", err)
	}
	defer rows.Close()

	m.mu.Lock()
	defer m.mu.Unlock()
	for rows.Next() {
		var (
			s                   Session
			harness, state      string
			startedStr, stopped string
			readOnlyInt         int
		)
		if err := rows.Scan(
			&s.ID, &s.ClientID, &harness, &s.TicketID, &s.Image, &s.ContainerID, &s.ContainerName,
			&s.NetworkName, &s.ProxyListenAddr, &s.HostWorkDir, &s.ContainerWorkDir,
			&readOnlyInt, &state, &startedStr, &stopped,
		); err != nil {
			return fmt.Errorf("scan session: %w", err)
		}
		s.Harness = clients.Harness(harness)
		s.State = State(state)
		s.ReadOnly = readOnlyInt != 0
		if t, err := time.Parse(time.RFC3339Nano, startedStr); err == nil {
			s.StartedAt = t
		}
		if stopped != "" {
			if t, err := time.Parse(time.RFC3339Nano, stopped); err == nil {
				s.StoppedAt = t
			}
		}
		m.sessions[s.ID] = s
		if s.State == StateRunning && !s.ReadOnly {
			m.writeLocks[lockKey(s.HostWorkDir)] = s.ID
		}
	}
	return rows.Err()
}

func (m *Manager) persistSession(s Session) error {
	if m.db == nil {
		return nil
	}
	readOnlyInt := 0
	if s.ReadOnly {
		readOnlyInt = 1
	}
	stoppedStr := ""
	if !s.StoppedAt.IsZero() {
		stoppedStr = s.StoppedAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := m.db.Exec(`
		INSERT INTO sessions (
			id, client_id, harness, ticket_id, image, container_id, container_name,
			network_name, proxy_listen_addr, host_work_dir, container_work_dir,
			read_only, state, started_at, stopped_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			container_id = excluded.container_id,
			container_name = excluded.container_name,
			network_name = excluded.network_name,
			proxy_listen_addr = excluded.proxy_listen_addr,
			state = excluded.state,
			stopped_at = excluded.stopped_at`,
		s.ID, s.ClientID, string(s.Harness), s.TicketID, s.Image, s.ContainerID, s.ContainerName,
		s.NetworkName, s.ProxyListenAddr, s.HostWorkDir, s.ContainerWorkDir,
		readOnlyInt, string(s.State), s.StartedAt.UTC().Format(time.RFC3339Nano), stoppedStr,
	)
	if err != nil {
		return fmt.Errorf("persist session %q: %w", s.ID, err)
	}
	return nil
}

// Recover cleans up orphaned factory-managed session containers on startup and marks
// previously running sessions whose containers are gone or stopped as lost.
func (m *Manager) Recover(ctx context.Context) (RecoveryReport, error) {
	containers, err := m.rt.ListSessionContainers(ctx)
	if err != nil {
		return RecoveryReport{}, err
	}

	m.mu.Lock()
	known := maps.Clone(m.sessions)
	live := maps.Clone(m.liveInProcess)
	m.mu.Unlock()

	var report RecoveryReport
	var errs []error
	aliveRunning := make(map[string]bool)
	stillRunning := make(map[string]bool)

	for _, c := range containers {
		sess, ok := known[c.SessionID]
		// Only keep containers attached to live sessions in this process. Surviving containers
		// from a prior process have no terminal/broker attachment, so stop them and mark lost.
		if !ok || !live[c.SessionID] || sess.State != StateRunning || !c.Running || c.ID != sess.ContainerID {
			if err := m.rt.StopSessionContainer(ctx, c.ID); err != nil {
				errs = append(errs, err)
				if c.Running && c.SessionID != "" {
					stillRunning[c.SessionID] = true
				}
			} else {
				report.RemovedContainers = append(report.RemovedContainers, c.ID)
			}
			continue
		}
		aliveRunning[c.SessionID] = true
	}

	keepActive := maps.Clone(aliveRunning)
	for id := range stillRunning {
		keepActive[id] = true
	}
	if cleaner, ok := m.rt.(OrphanResourceCleaner); ok {
		remCtrs, remNets, cleanErr := cleaner.CleanupOrphanSessionResources(ctx, keepActive)
		report.RemovedContainers = append(report.RemovedContainers, remCtrs...)
		report.RemovedNetworks = append(report.RemovedNetworks, remNets...)
		if cleanErr != nil {
			errs = append(errs, cleanErr)
		}
	}

	var lostUpdates []Session
	resyncClients := make(map[string]string)
	m.mu.Lock()
	for id, knownSess := range known {
		if knownSess.State != StateRunning {
			continue
		}
		if aliveRunning[id] || stillRunning[id] {
			continue
		}
		sess, ok := m.sessions[id]
		if !ok || sess.State != StateRunning || sess.ContainerID != knownSess.ContainerID {
			continue
		}
		sess.State = StateLost
		sess.StoppedAt = m.now().UTC()
		m.sessions[id] = sess
		delete(m.liveInProcess, id)
		if m.unregisterBrokerPortLocked(sess.ClientID, id) && sess.NetworkName != "" {
			resyncClients[sess.ClientID] = sess.NetworkName
		}
		if key := lockKey(sess.HostWorkDir); !sess.ReadOnly && m.writeLocks[key] == id {
			delete(m.writeLocks, key)
		}
		lostUpdates = append(lostUpdates, sess)
		report.LostSessions = append(report.LostSessions, id)
	}
	m.mu.Unlock()

	slices.Sort(report.RemovedContainers)
	slices.Sort(report.RemovedNetworks)
	slices.Sort(report.LostSessions)

	for _, sess := range lostUpdates {
		if err := m.persistSession(sess); err != nil {
			errs = append(errs, err)
		}
	}
	resyncClientIDs := make([]string, 0, len(resyncClients))
	for clientID := range resyncClients {
		resyncClientIDs = append(resyncClientIDs, clientID)
	}
	slices.Sort(resyncClientIDs)
	for _, clientID := range resyncClientIDs {
		if err := m.resyncClientEgress(ctx, clientID, resyncClients[clientID]); err != nil {
			errs = append(errs, err)
		}
	}

	if m.audit != nil && (len(report.RemovedContainers) > 0 || len(report.RemovedNetworks) > 0 || len(report.LostSessions) > 0) {
		_, _ = m.audit.Append(ctx, audit.Event{
			Kind:  audit.KindSessionRecover,
			Actor: "factory",
			Summary: fmt.Sprintf(
				"recovered sessions: %d orphaned containers removed, %d orphaned networks removed, %d sessions marked lost",
				len(report.RemovedContainers), len(report.RemovedNetworks), len(report.LostSessions),
			),
			Details: map[string]any{
				"action":             "startup_recover",
				"removed_containers": report.RemovedContainers,
				"removed_networks":   report.RemovedNetworks,
				"lost_sessions":      report.LostSessions,
			},
		})
	}
	return report, errors.Join(errs...)
}

// RestartLost starts a fresh session container on the same client, harness, and workdir
// as a previously lost session and records the restart in the audit log.
func (m *Manager) RestartLost(ctx context.Context, sessionID string) (Session, error) {
	m.mu.Lock()
	sess, ok := m.sessions[sessionID]
	m.mu.Unlock()
	if !ok {
		return Session{}, fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
	}
	if sess.State != StateLost {
		return Session{}, fmt.Errorf("%w: session %s is %s", ErrSessionNotLost, sessionID, sess.State)
	}

	newSess, err := m.Start(ctx, StartRequest{
		ClientID:  sess.ClientID,
		Harness:   sess.Harness,
		TicketID:  sess.TicketID,
		Image:     sess.Image,
		WorkDir:   relativeWorkDir(sess.ContainerWorkDir),
		ReadOnly:  sess.ReadOnly,
		Tty:       true,
		OpenStdin: true,
	})
	if err != nil {
		return Session{}, err
	}
	if m.audit != nil {
		_, _ = m.audit.Append(ctx, audit.Event{
			Kind:      audit.KindSessionRecover,
			ClientID:  newSess.ClientID,
			SessionID: newSess.ID,
			Actor:     "factory",
			Summary:   fmt.Sprintf("restarted lost session %s as %s", sess.ID, newSess.ID),
			Details: map[string]any{
				"action":              "restart_lost",
				"previous_session_id": sess.ID,
				"new_session_id":      newSess.ID,
				"harness":             string(newSess.Harness),
				"work_dir":            newSess.HostWorkDir,
			},
		})
	}
	return newSess, nil
}

func relativeWorkDir(containerWorkDir string) string {
	trimmed := strings.TrimSpace(containerWorkDir)
	if trimmed == "" || trimmed == "/work" {
		return ""
	}
	return strings.TrimPrefix(trimmed, "/work/")
}
