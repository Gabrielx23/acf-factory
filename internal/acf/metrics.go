package acf

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type LocalMetricsRequest struct {
	SessionID string `json:"session_id"`
	RepoPath  string `json:"repo_path,omitempty"`
	JobType   string `json:"job_type,omitempty"`
	Tokens    string `json:"tokens,omitempty"`     // optional: leave empty when unreported (never guess)
	CostUSD   string `json:"cost_usd,omitempty"`   // optional: leave empty when unreported (never guess)
	BudgetUSD string `json:"budget_usd,omitempty"` // optional
	Rework    int    `json:"rework,omitempty"`
	Approved  bool   `json:"approved,omitempty"`
}

// RecordLocalMetrics runs acf/scripts/collect-metrics.sh --local strictly inside
// the session container in the target repo directory without guessing unreported token/cost values (T-36a).
func (s *Service) RecordLocalMetrics(ctx context.Context, req LocalMetricsRequest) (string, error) {
	if s.runner == nil {
		return "", errors.New("session runner unavailable")
	}
	if strings.TrimSpace(req.SessionID) == "" {
		return "", errors.New("session_id is required")
	}
	for _, f := range []string{req.JobType, req.Tokens, req.CostUSD, req.BudgetUSD} {
		if strings.ContainsAny(f, "|\r\n\x00") {
			return "", errors.New("metrics fields cannot contain pipes or newlines")
		}
	}
	containerDir, err := containerWorkDirForRepo(req.RepoPath)
	if err != nil {
		return "", err
	}
	jobType := cmp.Or(strings.TrimSpace(req.JobType), "build-from-spec")
	approved := "false"
	if req.Approved {
		approved = "true"
	}
	cmd := []string{
		"sh", "-c", `cd "$1" && shift && exec "$@"`, "_", containerDir,
		"sh", "acf/scripts/collect-metrics.sh", "--local",
		"--job-type", jobType,
		"--tokens", strings.TrimSpace(req.Tokens),
		"--cost", strings.TrimSpace(req.CostUSD),
		"--budget", strings.TrimSpace(req.BudgetUSD),
		"--rework", strconv.Itoa(max(0, req.Rework)),
		"--approved", approved,
	}
	res, err := s.runner.ExecInSession(ctx, req.SessionID, cmd)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("collect-metrics.sh --local failed (exit %d): %s %s", res.ExitCode, res.Stdout, res.Stderr)
	}
	return strings.TrimSpace(res.Stdout), nil
}
