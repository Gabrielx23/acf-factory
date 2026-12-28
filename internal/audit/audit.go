// Package audit provides an append-only SQLite audit log with secret scrubbing.
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	DBFileName   = "factory.db"
	DefaultLimit = 100
	MaxLimit     = 500
	redacted     = "[REDACTED]"
)

// EventKind identifies the category of a security-relevant factory event.
type EventKind string

const (
	KindSessionStart      EventKind = "session.start"
	KindSessionStop       EventKind = "session.stop"
	KindSessionRecover    EventKind = "session.recover"
	KindBrokerDecision    EventKind = "broker.decision"
	KindACFStatusFlip     EventKind = "acf.status_flip"
	KindSnapshotRestore   EventKind = "snapshot.restore"
	KindSharedAccountWarn EventKind = "shared_account.warning"
)

var (
	ErrInvalidEvent  = errors.New("invalid audit event")
	ErrInvalidFilter = errors.New("invalid audit filter")
)

// Event represents a single append-only audit log entry.
type Event struct {
	ID        int64          `json:"id"`
	TS        time.Time      `json:"ts"`
	Kind      EventKind      `json:"kind"`
	ClientID  string         `json:"client_id,omitempty"`
	SessionID string         `json:"session_id,omitempty"`
	Actor     string         `json:"actor,omitempty"`
	Summary   string         `json:"summary"`
	Details   map[string]any `json:"details,omitempty"`
}

// Filter constrains read-only audit log queries.
type Filter struct {
	ClientID string
	Kind     EventKind
	Limit    int
	BeforeID int64
}

// Store persists and queries append-only audit events in SQLite.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS audit_events (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	ts           TEXT NOT NULL,
	kind         TEXT NOT NULL,
	client_id    TEXT NOT NULL DEFAULT '',
	session_id   TEXT NOT NULL DEFAULT '',
	actor        TEXT NOT NULL DEFAULT '',
	summary      TEXT NOT NULL,
	details_json TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_audit_events_client_id_id
	ON audit_events (client_id, id DESC);

CREATE INDEX IF NOT EXISTS idx_audit_events_kind_id
	ON audit_events (kind, id DESC);

CREATE TRIGGER IF NOT EXISTS audit_events_no_update
BEFORE UPDATE ON audit_events
BEGIN
	SELECT RAISE(ABORT, 'audit_events is append-only: UPDATE is forbidden');
END;

CREATE TRIGGER IF NOT EXISTS audit_events_no_delete
BEFORE DELETE ON audit_events
BEGIN
	SELECT RAISE(ABORT, 'audit_events is append-only: DELETE is forbidden');
END;
`

// Open opens or creates <dataDir>/factory.db in WAL mode with 0600 permissions
// and applies the append-only audit schema.
func Open(dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("data directory is required")
	}
	cleanDir := filepath.Clean(dataDir)
	if err := os.MkdirAll(cleanDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory %q: %w", cleanDir, err)
	}
	if err := os.Chmod(cleanDir, 0o700); err != nil {
		return nil, fmt.Errorf("chmod data directory %q: %w", cleanDir, err)
	}
	dbPath := filepath.Join(cleanDir, DBFileName)
	if info, err := os.Lstat(dbPath); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("db path %q must be a regular file", dbPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat db file %q: %w", dbPath, err)
	}
	f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("ensure db file %q: %w", dbPath, err)
	}
	_ = f.Close()
	if err := os.Chmod(dbPath, 0o600); err != nil {
		return nil, fmt.Errorf("chmod db file %q: %w", dbPath, err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)

	var journalMode string
	if err := db.QueryRow("PRAGMA journal_mode=WAL;").Scan(&journalMode); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("enable WAL mode: %w", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		_ = db.Close()
		return nil, fmt.Errorf("expected WAL journal_mode, got %q", journalMode)
	}
	for _, pragma := range []string{
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA recursive_triggers=ON;",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("apply %q: %w", pragma, err)
		}
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate audit schema: %w", err)
	}
	return &Store{db: db, now: time.Now}, nil
}

// Close closes the underlying SQLite database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Append scrubs secrets from ev and inserts it into audit_events.
func (s *Store) Append(ctx context.Context, ev Event) (Event, error) {
	if s == nil || s.db == nil {
		return Event{}, errors.New("audit store is not initialized")
	}
	kind := EventKind(strings.TrimSpace(string(ev.Kind)))
	summary := strings.TrimSpace(ev.Summary)
	if kind == "" || summary == "" {
		return Event{}, fmt.Errorf("%w: kind and summary are required", ErrInvalidEvent)
	}
	if !validKindRe.MatchString(string(kind)) {
		return Event{}, fmt.Errorf("%w: kind must match [a-z0-9._-]+", ErrInvalidEvent)
	}

	ts := ev.TS
	if ts.IsZero() {
		ts = s.now()
	}
	ts = ts.UTC()

	details, err := normalizeAndScrubDetails(ev.Details)
	if err != nil {
		return Event{}, err
	}

	scrubbed := Event{
		TS:        ts,
		Kind:      kind,
		ClientID:  scrubString(strings.TrimSpace(ev.ClientID)),
		SessionID: scrubString(strings.TrimSpace(ev.SessionID)),
		Actor:     scrubString(strings.TrimSpace(ev.Actor)),
		Summary:   scrubString(summary),
		Details:   details,
	}

	detailsJSON := "{}"
	if len(scrubbed.Details) > 0 {
		raw, err := json.Marshal(scrubbed.Details)
		if err != nil {
			return Event{}, fmt.Errorf("%w: marshal details: %v", ErrInvalidEvent, err)
		}
		detailsJSON = string(raw)
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_events (ts, kind, client_id, session_id, actor, summary, details_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		scrubbed.TS.Format(time.RFC3339Nano),
		string(scrubbed.Kind),
		scrubbed.ClientID,
		scrubbed.SessionID,
		scrubbed.Actor,
		scrubbed.Summary,
		detailsJSON,
	)
	if err != nil {
		return Event{}, fmt.Errorf("insert audit event: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Event{}, fmt.Errorf("read inserted audit event id: %w", err)
	}
	scrubbed.ID = id
	return scrubbed, nil
}

// Query returns audit events matching f, ordered newest-first (descending id).
func (s *Store) Query(ctx context.Context, f Filter) ([]Event, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("audit store is not initialized")
	}
	if f.Limit < 0 || f.BeforeID < 0 {
		return nil, fmt.Errorf("%w: limit and before_id must be non-negative", ErrInvalidFilter)
	}
	limit := f.Limit
	if limit == 0 {
		limit = DefaultLimit
	} else if limit > MaxLimit {
		limit = MaxLimit
	}

	var where []string
	var args []any
	if cid := strings.TrimSpace(f.ClientID); cid != "" {
		where = append(where, "client_id = ?")
		args = append(args, cid)
	}
	if kind := strings.TrimSpace(string(f.Kind)); kind != "" {
		where = append(where, "kind = ?")
		args = append(args, kind)
	}
	if f.BeforeID > 0 {
		where = append(where, "id < ?")
		args = append(args, f.BeforeID)
	}

	query := `SELECT id, ts, kind, client_id, session_id, actor, summary, details_json FROM audit_events`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query audit events: %w", err)
	}
	defer rows.Close()

	events := []Event{}
	for rows.Next() {
		var (
			ev          Event
			tsStr       string
			kindStr     string
			detailsJSON string
		)
		if err := rows.Scan(&ev.ID, &tsStr, &kindStr, &ev.ClientID, &ev.SessionID, &ev.Actor, &ev.Summary, &detailsJSON); err != nil {
			return nil, fmt.Errorf("scan audit event: %w", err)
		}
		ev.Kind = EventKind(kindStr)
		if parsed, err := time.Parse(time.RFC3339Nano, tsStr); err == nil {
			ev.TS = parsed
		}
		if detailsJSON != "" && detailsJSON != "{}" {
			var details map[string]any
			if err := json.Unmarshal([]byte(detailsJSON), &details); err == nil && len(details) > 0 {
				ev.Details = details
			}
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit events: %w", err)
	}
	return events, nil
}

var (
	validKindRe  = regexp.MustCompile(`^[a-z0-9._-]+$`)
	authHeaderRe = regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|(?:(?:bearer|basic|token)\s+)?(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s,;"]+))`)
	bearerRe     = regexp.MustCompile(`(?i)\b(bearer\s+)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[A-Za-z0-9._~+/=-]{6,})`)
	queryTokenRe = regexp.MustCompile(`(?i)([?&][A-Za-z0-9_.-]*(?:token|api[_-]?key|apikey|secret|password|passwd|auth)=)[^&\s"']+`)
	knownKeyRe   = regexp.MustCompile(`\b(?:sk-ant-[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9_]{12,}|github_pat_[A-Za-z0-9_]{16,}|AIza[0-9A-Za-z_-]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16})\b`)
	kvSecretRe   = regexp.MustCompile(`(?i)\b([A-Za-z0-9_.-]*(?:api[_-]?key|apikey|token|secret|password|passwd|cookie|credential|private[_-]?key|access[_-]?key))\s*[:=]\s*(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s,;"]+)`)
)

func scrubString(s string) string {
	s = authHeaderRe.ReplaceAllString(s, "${1}"+redacted)
	s = bearerRe.ReplaceAllString(s, "${1}"+redacted)
	s = queryTokenRe.ReplaceAllString(s, "${1}"+redacted)
	s = knownKeyRe.ReplaceAllString(s, redacted)
	s = kvSecretRe.ReplaceAllString(s, "${1}="+redacted)
	return s
}

func isSensitiveKey(k string) bool {
	lk := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "-", "_")
	for _, needle := range []string{
		"token", "secret", "password", "passwd", "api_key", "apikey",
		"authorization", "bearer", "cookie", "credential", "private_key",
		"access_key",
	} {
		if strings.Contains(lk, needle) {
			return true
		}
	}
	return false
}

func normalizeAndScrubDetails(details map[string]any) (map[string]any, error) {
	if len(details) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return nil, fmt.Errorf("%w: marshal details: %v", ErrInvalidEvent, err)
	}
	var normalized map[string]any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return nil, fmt.Errorf("%w: normalize details: %v", ErrInvalidEvent, err)
	}
	return scrubMap(normalized), nil
}

func scrubMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if isSensitiveKey(k) {
			out[k] = redacted
			continue
		}
		out[k] = scrubValue(v)
	}
	return out
}

func scrubValue(v any) any {
	switch val := v.(type) {
	case string:
		return scrubString(val)
	case map[string]any:
		return scrubMap(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = scrubValue(item)
		}
		return out
	default:
		return v
	}
}
