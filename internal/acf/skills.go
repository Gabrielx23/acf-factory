package acf

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

var (
	ErrDisallowedSkill = errors.New("ACF skill is not on the allowlist")
	ErrSkillNotFound   = errors.New("skill run not found")

	AllowedSkills = []string{
		"grill-me",
		"probe",
		"kb-ingest",
		"session-sync",
		"blind-review",
		"kickoff",
		"configure",
		"decision-record",
		"architecture-view",
		"build-from-spec",
		"frontend-build",
	}
)

type SkillRun struct {
	ID         string    `json:"id"`
	ClientID   string    `json:"client_id"`
	RepoPath   string    `json:"repo_path"`
	Skill      string    `json:"skill"`
	TargetPath string    `json:"target_path,omitempty"`
	Screen     string    `json:"screen,omitempty"`
	SessionID  string    `json:"session_id,omitempty"`
	Harness    string    `json:"harness,omitempty"`
	Status     string    `json:"status"` // running | completed | failed
	Result     string    `json:"result,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type SkillRunRequest struct {
	ClientID   string
	ClientRoot string
	RepoPath   string
	Skill      string
	TargetPath string
	Screen     string
	Harness    clients.Harness
	ReadOnly   bool
	PromptNote string
}

// RunSkill validates the skill against AllowedSkills, confines repo/target paths,
// starts a fixed-task session container, and persists the run in SQLite (T-30).
func (s *Service) RunSkill(ctx context.Context, req SkillRunRequest) (SkillRun, error) {
	skill := strings.TrimSpace(req.Skill)
	if !slices.Contains(AllowedSkills, skill) {
		return SkillRun{}, fmt.Errorf("%w: %q", ErrDisallowedSkill, skill)
	}
	if s.runner == nil {
		return SkillRun{}, errors.New("session runner unavailable")
	}
	if _, _, err := resolveConfinedRepo(req.ClientRoot, req.RepoPath); err != nil {
		return SkillRun{}, err
	}
	target := strings.TrimSpace(req.TargetPath)
	if target != "" && (hasDotDot(target) || strings.HasPrefix(target, "/") || strings.ContainsRune(target, 0)) {
		return SkillRun{}, fmt.Errorf("%w: invalid target path %q", ErrPathEscape, target)
	}
	harness := req.Harness
	if harness == "" {
		if s.clients != nil {
			if rec, err := s.clients.Get(req.ClientID); err == nil {
				harness = rec.Profile.DefaultHarness
			}
		}
		harness = cmp.Or(harness, clients.HarnessClaude)
	}
	prompt := buildSkillPrompt(skill, target, req.PromptNote)
	cmd := harnessSkillCommand(harness, prompt)
	readOnly := req.ReadOnly || skill == "blind-review"

	sess, err := s.runner.Start(ctx, sessions.StartRequest{
		ClientID:  req.ClientID,
		Harness:   harness,
		TicketID:  "acf-" + skill,
		WorkDir:   normalizeRepoPath(req.RepoPath),
		ReadOnly:  readOnly,
		Cmd:       cmd,
		Tty:       true,
		OpenStdin: true,
	})
	if err != nil {
		return SkillRun{}, err
	}
	now := s.now().UTC()
	run := SkillRun{
		ID:         newID("skl", now),
		ClientID:   strings.TrimSpace(req.ClientID),
		RepoPath:   normalizeRepoPath(req.RepoPath),
		Skill:      skill,
		TargetPath: target,
		Screen:     strings.TrimSpace(req.Screen),
		SessionID:  sess.ID,
		Harness:    string(sess.Harness),
		Status:     "running",
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO skill_runs (id, client_id, repo_path, skill, target_path, screen, session_id, harness, status, result, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.ClientID, run.RepoPath, run.Skill, run.TargetPath, run.Screen,
		run.SessionID, run.Harness, run.Status, run.Result,
		run.CreatedAt.Format(time.RFC3339Nano), run.UpdatedAt.Format(time.RFC3339Nano),
	); err != nil {
		return SkillRun{}, err
	}
	return run, nil
}

func (s *Service) ListSkillRuns(ctx context.Context, clientID, screen string) ([]SkillRun, error) {
	query := `SELECT id, client_id, repo_path, skill, target_path, screen, session_id, harness, status, result, created_at, updated_at FROM skill_runs`
	var where []string
	var args []any
	if c := strings.TrimSpace(clientID); c != "" {
		where = append(where, "client_id = ?")
		args = append(args, c)
	}
	if sc := strings.TrimSpace(screen); sc != "" {
		where = append(where, "screen = ?")
		args = append(args, sc)
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at DESC LIMIT 100"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillRun{}
	for rows.Next() {
		var r SkillRun
		var cStr, uStr string
		if err := rows.Scan(&r.ID, &r.ClientID, &r.RepoPath, &r.Skill, &r.TargetPath, &r.Screen, &r.SessionID, &r.Harness, &r.Status, &r.Result, &cStr, &uStr); err != nil {
			return nil, err
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, cStr)
		r.UpdatedAt, _ = time.Parse(time.RFC3339Nano, uStr)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) UpdateSkillRunResult(ctx context.Context, id, status, result string) error {
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE skill_runs SET status = ?, result = ?, updated_at = ? WHERE id = ?`, status, result, now, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrSkillNotFound, id)
	}
	return nil
}

func buildSkillPrompt(skill, target, note string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Run acf/skills/%s.md", skill)
	if target != "" {
		fmt.Fprintf(&b, " on %s", target)
	}
	b.WriteByte('.')
	if n := strings.TrimSpace(note); n != "" {
		b.WriteByte(' ')
		b.WriteString(n)
	}
	return b.String()
}

func harnessSkillCommand(h clients.Harness, prompt string) []string {
	if h == clients.HarnessAgy {
		return []string{"agy", "-i", prompt}
	}
	return []string{"claude", prompt}
}

func newID(prefix string, now time.Time) string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("%s-%d-%s", prefix, now.UnixNano(), hex.EncodeToString(rnd[:]))
}
