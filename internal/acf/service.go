package acf

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
	_ "modernc.org/sqlite"
)

const acfSchemaSQL = `
CREATE TABLE IF NOT EXISTS skill_runs (
	id           TEXT PRIMARY KEY,
	client_id    TEXT NOT NULL,
	repo_path    TEXT NOT NULL,
	skill        TEXT NOT NULL,
	target_path  TEXT NOT NULL DEFAULT '',
	screen       TEXT NOT NULL DEFAULT '',
	session_id   TEXT NOT NULL DEFAULT '',
	harness      TEXT NOT NULL DEFAULT '',
	status       TEXT NOT NULL,
	result       TEXT NOT NULL DEFAULT '',
	created_at   TEXT NOT NULL,
	updated_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS pipeline_runs (
	id                   TEXT PRIMARY KEY,
	client_id            TEXT NOT NULL,
	repo_path            TEXT NOT NULL,
	ref_id               TEXT NOT NULL,
	session_id           TEXT NOT NULL DEFAULT '',
	status               TEXT NOT NULL,
	local_checks_missing INTEGER NOT NULL DEFAULT 0,
	output               TEXT NOT NULL DEFAULT '',
	created_at           TEXT NOT NULL,
	finished_at          TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_lookup
	ON pipeline_runs (client_id, repo_path, ref_id, created_at DESC);

CREATE TABLE IF NOT EXISTS pipeline_steps (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id      TEXT NOT NULL,
	step_order  INTEGER NOT NULL,
	name        TEXT NOT NULL,
	status      TEXT NOT NULL,
	log         TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS blind_reviews (
	id                 TEXT PRIMARY KEY,
	client_id          TEXT NOT NULL,
	repo_path          TEXT NOT NULL,
	ref_id             TEXT NOT NULL,
	ticket_id          TEXT NOT NULL DEFAULT '',
	builder_session_id TEXT NOT NULL DEFAULT '',
	builder_harness    TEXT NOT NULL DEFAULT '',
	review_session_id  TEXT NOT NULL DEFAULT '',
	review_harness     TEXT NOT NULL,
	family_mode        TEXT NOT NULL,
	verdict            TEXT NOT NULL,
	findings           TEXT NOT NULL DEFAULT '',
	sent_to_builder_at TEXT NOT NULL DEFAULT '',
	created_at         TEXT NOT NULL,
	updated_at         TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_blind_reviews_lookup
	ON blind_reviews (client_id, repo_path, ref_id, created_at DESC);
`

// SessionRunner is the narrow boundary required by acf.Service to launch and run
// tasks strictly inside client session containers (satisfied by *sessions.Manager).
type SessionRunner interface {
	Start(ctx context.Context, req sessions.StartRequest) (sessions.Session, error)
	ExecInSession(ctx context.Context, sessionID string, cmd []string) (sessions.ExecResult, error)
}

var _ SessionRunner = (*sessions.Manager)(nil)

// Options configures acf.Service.
type Options struct {
	DataDir string
	Clients *clients.Store
	Audit   *audit.Store
	Runner  SessionRunner
	Now     func() time.Time
}

// Service coordinates ACF bundle ops, status flips, skill runs, local pipelines,
// blind reviews, local metrics, and push-gate verification.
type Service struct {
	db      *sql.DB
	clients *clients.Store
	audit   *audit.Store
	runner  SessionRunner
	now     func() time.Time
}

var _ gitbroker.PushGateChecker = (*Service)(nil)

func NewService(opts Options) (*Service, error) {
	if strings.TrimSpace(opts.DataDir) == "" {
		return nil, errors.New("acf service requires DataDir")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	cleanDir := filepath.Clean(opts.DataDir)
	if err := errors.Join(os.MkdirAll(cleanDir, 0o700), os.Chmod(cleanDir, 0o700)); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(cleanDir, audit.DBFileName)
	if info, err := os.Lstat(dbPath); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("db path %q must be a regular file", dbPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	_ = os.Chmod(dbPath, 0o600)

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA busy_timeout=5000;", "PRAGMA journal_mode=WAL;", "PRAGMA synchronous=NORMAL;"} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(acfSchemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate acf schema: %w", err)
	}
	return &Service{
		db:      db,
		clients: opts.Clients,
		audit:   opts.Audit,
		runner:  opts.Runner,
		now:     opts.Now,
	}, nil
}

func (s *Service) SetRunner(r SessionRunner) {
	if s != nil {
		s.runner = r
	}
}

func (s *Service) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// CheckCommitGate implements gitbroker.PushGateChecker using persisted pipeline
// and blind-review records bound to commitSHA.
func (s *Service) CheckCommitGate(ctx context.Context, clientID, repoDir, commitSHA string, requireBlindReview bool) (gitbroker.PushGateStatus, error) {
	if strings.TrimSpace(commitSHA) == "" {
		return gitbroker.PushGateStatus{Reason: "empty commit SHA"}, nil
	}
	if s.clients == nil {
		return gitbroker.PushGateStatus{Reason: "client store unavailable"}, errors.New("client store unavailable for push gate")
	}
	rec, err := s.clients.Get(clientID)
	if err != nil {
		return gitbroker.PushGateStatus{}, fmt.Errorf("resolve client for push gate: %w", err)
	}
	if rec.Broken {
		return gitbroker.PushGateStatus{Reason: "client profile is broken"}, fmt.Errorf("client %q profile is broken", clientID)
	}
	canonRoot, err := filepath.EvalSymlinks(filepath.Clean(rec.Profile.Root))
	if err != nil {
		return gitbroker.PushGateStatus{}, fmt.Errorf("canonicalize client root for push gate: %w", err)
	}
	canonRepo, err := filepath.EvalSymlinks(filepath.Clean(repoDir))
	if err != nil {
		return gitbroker.PushGateStatus{}, fmt.Errorf("canonicalize repo dir for push gate: %w", err)
	}
	rel, err := filepath.Rel(canonRoot, canonRepo)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return gitbroker.PushGateStatus{}, fmt.Errorf("%w: push gate repo dir outside client root", ErrPathEscape)
	}
	repoPath := normalizeRepoPath(rel)
	// Also check parent repo path when running inside a ticket worktree (.worktrees/<repo>/<ticket>).
	candidates := []string{repoPath}
	parts := strings.Split(repoPath, "/")
	if len(parts) == 3 && parts[0] == ".worktrees" {
		candidates = append(candidates, parts[1])
	}
	pipelineOK := false
	matchedPath := repoPath
	for _, cand := range candidates {
		ok, pErr := s.LatestGreenPipeline(ctx, clientID, cand, commitSHA)
		if pErr != nil {
			return gitbroker.PushGateStatus{}, pErr
		}
		if ok {
			pipelineOK = true
			matchedPath = cand
			break
		}
	}
	st := gitbroker.PushGateStatus{PipelinePassed: pipelineOK}
	if !pipelineOK {
		st.Reason = "no green local pipeline recorded for commit"
	}
	for _, cand := range []string{matchedPath, repoPath} {
		rev, ok, rErr := s.LatestBlindReview(ctx, clientID, cand, commitSHA)
		if rErr != nil {
			return gitbroker.PushGateStatus{}, rErr
		}
		if ok {
			st.ReviewVerdict = rev.Verdict
			st.ReviewFamilyMode = rev.FamilyMode
			st.ReviewApproved = rev.Verdict == VerdictApprove
			break
		}
	}
	if !st.ReviewApproved && st.ReviewVerdict == "" && requireBlindReview {
		st.ReviewVerdict = "missing"
	}
	return st, nil
}
