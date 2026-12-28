package acf

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

var hexRefRe = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

type PipelineStep struct {
	Order  int    `json:"order"`
	Name   string `json:"name"`
	Status string `json:"status"` // passed | failed | skipped
	Log    string `json:"log,omitempty"`
}

type PipelineRun struct {
	ID                 string         `json:"id"`
	ClientID           string         `json:"client_id"`
	RepoPath           string         `json:"repo_path"`
	RefID              string         `json:"ref_id"` // git commit SHA or plain-folder snapshot fingerprint
	SessionID          string         `json:"session_id,omitempty"`
	Status             string         `json:"status"` // passed | failed
	LocalChecksMissing bool           `json:"local_checks_missing,omitempty"`
	Output             string         `json:"output"`
	Steps              []PipelineStep `json:"steps"`
	CreatedAt          time.Time      `json:"created_at"`
	FinishedAt         time.Time      `json:"finished_at"`
}

type PipelineRunRequest struct {
	ClientID   string
	ClientRoot string
	RepoPath   string
	RefID      string
	SessionID  string
}

// RunLocalPipeline executes acf/scripts/local-pipeline.sh strictly inside the
// session container (offline from GitHub) and persists per-step results (T-34).
func (s *Service) RunLocalPipeline(ctx context.Context, req PipelineRunRequest) (PipelineRun, error) {
	if s.runner == nil {
		return PipelineRun{}, errors.New("session runner unavailable")
	}
	_, repoDir, err := resolveConfinedRepo(req.ClientRoot, req.RepoPath)
	if err != nil {
		return PipelineRun{}, err
	}
	refID := strings.TrimSpace(req.RefID)
	if refID == "" {
		return PipelineRun{}, errors.New("ref_id (commit SHA or snapshot fingerprint) is required")
	}
	_, lcErr := os.Stat(filepath.Join(repoDir, "acf-project", "local-checks.sh"))
	missingChecks := lcErr != nil

	containerDir, err := containerWorkDirForRepo(req.RepoPath)
	if err != nil {
		return PipelineRun{}, err
	}
	isGit := "0"
	if sessions.IsGitRepo(repoDir) {
		isGit = "1"
		if refID != "HEAD" && !hexRefRe.MatchString(refID) {
			return PipelineRun{}, fmt.Errorf("git ref_id %q must be HEAD or a 7-40 character hex commit SHA", refID)
		}
	}
	// Run git HEAD / clean-tree verification strictly inside the session container (never host git)
	// before invoking acf/scripts/local-pipeline.sh.
	script := `set -eu
cd "$1"
ref="$2"
is_git="$3"
if [ "$is_git" = "1" ] && [ "$ref" != "HEAD" ]; then
  head="$(git rev-parse HEAD)"
  case "$head" in
    "$ref"*) ;;
    *) printf 'git HEAD (%s) does not match ref_id (%s)\n' "$head" "$ref" >&2; exit 1 ;;
  esac
  if [ -n "$(git status --porcelain)" ]; then
    printf 'git working tree is dirty; commit changes before running pipeline for push gate\n' >&2
    exit 1
  fi
fi
exec sh acf/scripts/local-pipeline.sh`
	started := s.now().UTC()
	res, err := s.runner.ExecInSession(ctx, req.SessionID, []string{"sh", "-c", script, "_", containerDir, refID, isGit})
	if err != nil {
		return PipelineRun{}, err
	}
	finished := s.now().UTC()
	combined := strings.TrimSpace(res.Stdout + "\n" + res.Stderr)
	status := "passed"
	if res.ExitCode != 0 {
		status = "failed"
	}
	steps := parsePipelineSteps(combined, status, missingChecks)

	run := PipelineRun{
		ID:                 newID("pip", started),
		ClientID:           strings.TrimSpace(req.ClientID),
		RepoPath:           normalizeRepoPath(req.RepoPath),
		RefID:              refID,
		SessionID:          strings.TrimSpace(req.SessionID),
		Status:             status,
		LocalChecksMissing: missingChecks,
		Output:             combined,
		Steps:              steps,
		CreatedAt:          started,
		FinishedAt:         finished,
	}
	missInt := 0
	if missingChecks {
		missInt = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PipelineRun{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO pipeline_runs (id, client_id, repo_path, ref_id, session_id, status, local_checks_missing, output, created_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.ClientID, run.RepoPath, run.RefID, run.SessionID, run.Status,
		missInt, run.Output, run.CreatedAt.Format(time.RFC3339Nano), run.FinishedAt.Format(time.RFC3339Nano),
	); err != nil {
		_ = tx.Rollback()
		return PipelineRun{}, err
	}
	for _, st := range run.Steps {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO pipeline_steps (run_id, step_order, name, status, log)
			VALUES (?, ?, ?, ?, ?)`,
			run.ID, st.Order, st.Name, st.Status, st.Log,
		); err != nil {
			_ = tx.Rollback()
			return PipelineRun{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return PipelineRun{}, err
	}
	return run, nil
}

// LatestGreenPipeline returns true only if the most recent pipeline run for the exact
// (clientID, repoPath, refID) tuple passed.
func (s *Service) LatestGreenPipeline(ctx context.Context, clientID, repoPath, refID string) (bool, error) {
	var status string
	err := s.db.QueryRowContext(ctx, `
		SELECT status FROM pipeline_runs
		WHERE client_id = ? AND repo_path = ? AND ref_id = ?
		ORDER BY created_at DESC, id DESC LIMIT 1`,
		strings.TrimSpace(clientID), normalizeRepoPath(repoPath), strings.TrimSpace(refID),
	).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status == "passed", nil
}

func (s *Service) ListPipelineRuns(ctx context.Context, clientID, repoPath string) ([]PipelineRun, error) {
	query := `SELECT id, client_id, repo_path, ref_id, session_id, status, local_checks_missing, output, created_at, finished_at FROM pipeline_runs`
	var where []string
	var args []any
	if c := strings.TrimSpace(clientID); c != "" {
		where = append(where, "client_id = ?")
		args = append(args, c)
	}
	if r := strings.TrimSpace(repoPath); r != "" {
		where = append(where, "repo_path = ?")
		args = append(args, normalizeRepoPath(r))
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT 50"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PipelineRun{}
	for rows.Next() {
		var r PipelineRun
		var missInt int
		var cStr, fStr string
		if err := rows.Scan(&r.ID, &r.ClientID, &r.RepoPath, &r.RefID, &r.SessionID, &r.Status, &missInt, &r.Output, &cStr, &fStr); err != nil {
			return nil, err
		}
		r.LocalChecksMissing = missInt != 0
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, cStr)
		r.FinishedAt, _ = time.Parse(time.RFC3339Nano, fStr)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		sRows, err := s.db.QueryContext(ctx, `SELECT step_order, name, status, log FROM pipeline_steps WHERE run_id = ? ORDER BY step_order ASC`, out[i].ID)
		if err != nil {
			return nil, err
		}
		for sRows.Next() {
			var st PipelineStep
			if err := sRows.Scan(&st.Order, &st.Name, &st.Status, &st.Log); err == nil {
				out[i].Steps = append(out[i].Steps, st)
			}
		}
		_ = sRows.Close()
	}
	return out, nil
}

func parsePipelineSteps(output, overallStatus string, missingChecks bool) []PipelineStep {
	lines := strings.Split(output, "\n")
	var steps []PipelineStep
	var cur *PipelineStep
	flush := func() {
		if cur != nil {
			cur.Log = strings.TrimSpace(cur.Log)
			steps = append(steps, *cur)
			cur = nil
		}
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "[acf-local] ") {
			msg := strings.TrimPrefix(line, "[acf-local] ")
			if strings.HasPrefix(msg, "Local pipeline passed") {
				continue
			}
			flush()
			st := "passed"
			if strings.Contains(strings.ToLower(msg), "skipping") || strings.Contains(strings.ToLower(msg), "no local checks") {
				st = "skipped"
			}
			cur = &PipelineStep{Order: len(steps) + 1, Name: msg, Status: st}
			continue
		}
		if cur != nil {
			cur.Log += line + "\n"
		}
	}
	flush()
	if len(steps) == 0 {
		name := "local-pipeline.sh"
		if missingChecks {
			name = "local-pipeline.sh (project checks missing)"
		}
		steps = append(steps, PipelineStep{Order: 1, Name: name, Status: overallStatus, Log: output})
		return steps
	}
	if overallStatus == "failed" {
		// Mark last non-skipped step as failed.
		for i := len(steps) - 1; i >= 0; i-- {
			if steps[i].Status != "skipped" {
				steps[i].Status = "failed"
				break
			}
		}
	}
	return steps
}

// Verify err import stays clean.
var _ = fmt.Errorf

func containerWorkDirForRepo(repoPath string) (string, error) {
	norm := normalizeRepoPath(repoPath)
	if norm == "." {
		return "/work", nil
	}
	if strings.HasPrefix(norm, "/") || strings.ContainsRune(norm, 0) || hasDotDot(norm) || strings.ContainsAny(norm, "\r\n") {
		return "", fmt.Errorf("%w: invalid repo path %q", ErrPathEscape, repoPath)
	}
	return path.Join("/work", norm), nil
}
