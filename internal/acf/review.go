package acf

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

const (
	VerdictPending          = "PENDING"
	VerdictApprove          = "APPROVE"
	VerdictRequestChanges   = "REQUEST CHANGES"
	VerdictNeedsHumanReview = "NEEDS HUMAN REVIEW"
)

var (
	ErrPipelineRequired = errors.New("green local pipeline required before starting blind review")
	ErrReviewNotFound   = errors.New("blind review not found")
	ErrInvalidVerdict   = errors.New("invalid blind review verdict")
)

type BlindReview struct {
	ID               string    `json:"id"`
	ClientID         string    `json:"client_id"`
	RepoPath         string    `json:"repo_path"`
	RefID            string    `json:"ref_id"`
	TicketID         string    `json:"ticket_id,omitempty"`
	BuilderSessionID string    `json:"builder_session_id,omitempty"`
	BuilderHarness   string    `json:"builder_harness,omitempty"`
	ReviewSessionID  string    `json:"review_session_id,omitempty"`
	ReviewHarness    string    `json:"review_harness"`
	FamilyMode       string    `json:"family_mode"` // cross-family | same-family
	Verdict          string    `json:"verdict"`
	Findings         string    `json:"findings,omitempty"`
	SentToBuilderAt  string    `json:"sent_to_builder_at,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type StartReviewRequest struct {
	ClientID          string
	ClientRoot        string
	RepoPath          string
	RefID             string
	TicketID          string
	BuilderSessionID  string
	BuilderHarness    clients.Harness
	DiffSummary       string
	LoggedInHarnesses []clients.Harness // optional override for harnesses currently logged in
}

// StartBlindReview requires a green local pipeline for RefID, chooses the opposite
// harness (or marks same-family if only one harness is configured), and starts a
// fresh read-only review session (T-35).
// LoginChecker is an optional capability on SessionRunner (satisfied by *sessions.Manager)
// to probe which harnesses are currently authenticated inside client login volumes.
type LoginChecker interface {
	CheckLoginStatus(ctx context.Context, clientID string, harness clients.Harness) (sessions.LoginStatus, error)
}

var _ LoginChecker = (*sessions.Manager)(nil)

func (s *Service) detectLoggedInHarnesses(ctx context.Context, clientID string) []clients.Harness {
	lc, ok := s.runner.(LoginChecker)
	if !ok {
		return nil
	}
	var out []clients.Harness
	for _, h := range []clients.Harness{clients.HarnessClaude, clients.HarnessAgy} {
		if st, err := lc.CheckLoginStatus(ctx, clientID, h); err == nil && st.State == sessions.LoginStateAuthenticated {
			out = append(out, h)
		}
	}
	return out
}

func (s *Service) StartBlindReview(ctx context.Context, req StartReviewRequest) (BlindReview, error) {
	if s.runner == nil {
		return BlindReview{}, errors.New("session runner unavailable")
	}
	if _, _, err := resolveConfinedRepo(req.ClientRoot, req.RepoPath); err != nil {
		return BlindReview{}, err
	}
	refID := strings.TrimSpace(req.RefID)
	if refID == "" {
		return BlindReview{}, errors.New("ref_id is required")
	}
	okGreen, err := s.LatestGreenPipeline(ctx, req.ClientID, req.RepoPath, refID)
	if err != nil {
		return BlindReview{}, err
	}
	if !okGreen {
		return BlindReview{}, fmt.Errorf("%w for %s", ErrPipelineRequired, refID)
	}
	builderHarness := req.BuilderHarness
	if builderHarness == "" {
		builderHarness = clients.HarnessClaude
	}
	var loginVols map[clients.Harness]string
	if s.clients != nil {
		if rec, err := s.clients.Get(req.ClientID); err == nil {
			loginVols = rec.Profile.LoginVolumes
		}
	}
	loggedIn := req.LoggedInHarnesses
	if len(loggedIn) == 0 {
		loggedIn = s.detectLoggedInHarnesses(ctx, req.ClientID)
	}
	reviewHarness, familyMode := chooseReviewHarnessWithAvailability(builderHarness, loginVols, loggedIn)
	prompt := fmt.Sprintf(
		"Run acf/skills/blind-review.md in read-only mode on ref %s (ticket %s). Record verdict APPROVE, REQUEST CHANGES, or NEEDS HUMAN REVIEW with concrete findings.",
		refID, strings.TrimSpace(req.TicketID),
	)
	if d := strings.TrimSpace(req.DiffSummary); d != "" {
		prompt += "\n\nDiff summary:\n" + d
	}
	sess, err := s.runner.Start(ctx, sessions.StartRequest{
		ClientID:  req.ClientID,
		Harness:   reviewHarness,
		TicketID:  "review-" + strings.TrimSpace(req.TicketID),
		WorkDir:   normalizeRepoPath(req.RepoPath),
		ReadOnly:  true,
		Cmd:       harnessSkillCommand(reviewHarness, prompt),
		Tty:       true,
		OpenStdin: true,
	})
	if err != nil {
		return BlindReview{}, err
	}
	now := s.now().UTC()
	rev := BlindReview{
		ID:               newID("rev", now),
		ClientID:         strings.TrimSpace(req.ClientID),
		RepoPath:         normalizeRepoPath(req.RepoPath),
		RefID:            refID,
		TicketID:         strings.TrimSpace(req.TicketID),
		BuilderSessionID: strings.TrimSpace(req.BuilderSessionID),
		BuilderHarness:   string(builderHarness),
		ReviewSessionID:  sess.ID,
		ReviewHarness:    string(reviewHarness),
		FamilyMode:       familyMode,
		Verdict:          VerdictPending,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO blind_reviews (
			id, client_id, repo_path, ref_id, ticket_id, builder_session_id, builder_harness,
			review_session_id, review_harness, family_mode, verdict, findings, sent_to_builder_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rev.ID, rev.ClientID, rev.RepoPath, rev.RefID, rev.TicketID, rev.BuilderSessionID, rev.BuilderHarness,
		rev.ReviewSessionID, rev.ReviewHarness, rev.FamilyMode, rev.Verdict, rev.Findings, rev.SentToBuilderAt,
		rev.CreatedAt.Format(time.RFC3339Nano), rev.UpdatedAt.Format(time.RFC3339Nano),
	); err != nil {
		return BlindReview{}, err
	}
	return rev, nil
}

func chooseReviewHarness(builder clients.Harness, vols map[clients.Harness]string) (clients.Harness, string) {
	return chooseReviewHarnessWithAvailability(builder, vols, nil)
}

func chooseReviewHarnessWithAvailability(builder clients.Harness, vols map[clients.Harness]string, loggedIn []clients.Harness) (clients.Harness, string) {
	other := clients.HarnessAgy
	if builder == clients.HarnessAgy {
		other = clients.HarnessClaude
	}
	if len(loggedIn) > 0 {
		if slices.Contains(loggedIn, other) {
			return other, "cross-family"
		}
		return builder, "same-family"
	}
	if len(vols) == 0 {
		return other, "cross-family"
	}
	if strings.TrimSpace(vols[other]) != "" {
		return other, "cross-family"
	}
	return builder, "same-family"
}

func (s *Service) RecordReviewOutcome(ctx context.Context, id, verdict, findings string) (BlindReview, error) {
	v := strings.ToUpper(strings.TrimSpace(verdict))
	if v != VerdictApprove && v != VerdictRequestChanges && v != VerdictNeedsHumanReview {
		return BlindReview{}, fmt.Errorf("%w: %q", ErrInvalidVerdict, verdict)
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE blind_reviews SET verdict = ?, findings = ?, updated_at = ? WHERE id = ?`, v, strings.TrimSpace(findings), now, strings.TrimSpace(id))
	if err != nil {
		return BlindReview{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BlindReview{}, fmt.Errorf("%w: %s", ErrReviewNotFound, id)
	}
	return s.GetBlindReview(ctx, id)
}

func (s *Service) MarkFindingsSentToBuilder(ctx context.Context, id string) (BlindReview, error) {
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE blind_reviews SET sent_to_builder_at = ?, updated_at = ? WHERE id = ?`, now, now, strings.TrimSpace(id))
	if err != nil {
		return BlindReview{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BlindReview{}, fmt.Errorf("%w: %s", ErrReviewNotFound, id)
	}
	return s.GetBlindReview(ctx, id)
}

func (s *Service) GetBlindReview(ctx context.Context, id string) (BlindReview, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, client_id, repo_path, ref_id, ticket_id, builder_session_id, builder_harness,
		       review_session_id, review_harness, family_mode, verdict, findings, sent_to_builder_at, created_at, updated_at
		FROM blind_reviews WHERE id = ?`, strings.TrimSpace(id))
	rev, err := scanBlindReview(row)
	if errors.Is(err, sql.ErrNoRows) {
		return BlindReview{}, fmt.Errorf("%w: %s", ErrReviewNotFound, id)
	}
	return rev, err
}

func (s *Service) LatestBlindReview(ctx context.Context, clientID, repoPath, refID string) (BlindReview, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, client_id, repo_path, ref_id, ticket_id, builder_session_id, builder_harness,
		       review_session_id, review_harness, family_mode, verdict, findings, sent_to_builder_at, created_at, updated_at
		FROM blind_reviews
		WHERE client_id = ? AND repo_path = ? AND ref_id = ?
		ORDER BY created_at DESC, id DESC LIMIT 1`,
		strings.TrimSpace(clientID), normalizeRepoPath(repoPath), strings.TrimSpace(refID))
	rev, err := scanBlindReview(row)
	if errors.Is(err, sql.ErrNoRows) {
		return BlindReview{}, false, nil
	}
	if err != nil {
		return BlindReview{}, false, err
	}
	return rev, true, nil
}

func (s *Service) ListBlindReviews(ctx context.Context, clientID, repoPath string) ([]BlindReview, error) {
	query := `SELECT id, client_id, repo_path, ref_id, ticket_id, builder_session_id, builder_harness,
		review_session_id, review_harness, family_mode, verdict, findings, sent_to_builder_at, created_at, updated_at
		FROM blind_reviews`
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
	out := []BlindReview{}
	for rows.Next() {
		rev, err := scanBlindReview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	return out, rows.Err()
}

func scanBlindReview(sc interface{ Scan(...any) error }) (BlindReview, error) {
	var r BlindReview
	var cStr, uStr string
	if err := sc.Scan(
		&r.ID, &r.ClientID, &r.RepoPath, &r.RefID, &r.TicketID, &r.BuilderSessionID, &r.BuilderHarness,
		&r.ReviewSessionID, &r.ReviewHarness, &r.FamilyMode, &r.Verdict, &r.Findings, &r.SentToBuilderAt, &cStr, &uStr,
	); err != nil {
		return BlindReview{}, err
	}
	r.CreatedAt, _ = time.Parse(time.RFC3339Nano, cStr)
	r.UpdatedAt, _ = time.Parse(time.RFC3339Nano, uStr)
	return r, nil
}
