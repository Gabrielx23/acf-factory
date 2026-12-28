package acf

import (
	"context"
	"fmt"
	"strings"

	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
)

// InboxItem represents a single actionable entry in the Waiting-on-you inbox (T-33).
type InboxItem struct {
	ID       string `json:"id"`
	Category string `json:"category"` // adr | term | raw | review | git_write | blocked_host | broken_profile
	Severity string `json:"severity"` // warn | blocked | info
	ClientID string `json:"client_id"`
	RepoPath string `json:"repo_path,omitempty"`
	Summary  string `json:"summary"`
	Screen   string `json:"screen"` // decisions | knowledge | pipelines | overview | projects
	TargetID string `json:"target_id,omitempty"`
}

// BuildInbox aggregates actionable items across all clients without duplicating state.
func (s *Service) BuildInbox(ctx context.Context, clientRecs []clients.Record, pendingWrites []gitbroker.WriteRequest, blockedHosts []egress.BlockedEvent) []InboxItem {
	items := []InboxItem{}
	for _, rec := range clientRecs {
		cid := rec.Profile.ID
		if rec.Broken {
			items = append(items, InboxItem{
				ID: "broken:" + cid, Category: "broken_profile", Severity: "blocked",
				ClientID: cid, Summary: fmt.Sprintf("%s profile broken: %s", rec.Profile.Name, rec.BrokenReason),
				Screen: "projects", TargetID: cid,
			})
			continue
		}
		repos := []string{"."}
		if len(rec.Profile.Projects) > 0 {
			repos = make([]string, 0, len(rec.Profile.Projects))
			for _, pr := range rec.Profile.Projects {
				repos = append(repos, pr.Path)
			}
		}
		for _, rp := range repos {
			view, err := ReadRepo(rec.Profile.Root, rp)
			if err != nil {
				continue
			}
			for _, adr := range view.Decisions {
				if strings.EqualFold(adr.Status, "Proposed") {
					items = append(items, InboxItem{
						ID:       fmt.Sprintf("adr:%s:%s:%s", cid, view.RepoPath, adr.Path),
						Category: "adr", Severity: "warn", ClientID: cid, RepoPath: view.RepoPath,
						Summary: fmt.Sprintf("Proposed ADR: %s", adr.Title), Screen: "decisions", TargetID: adr.Path,
					})
				}
			}
			for _, lang := range view.Language {
				if strings.EqualFold(lang.Status, "unconfirmed") {
					items = append(items, InboxItem{
						ID:       fmt.Sprintf("term:%s:%s:%s", cid, view.RepoPath, lang.Path),
						Category: "term", Severity: "warn", ClientID: cid, RepoPath: view.RepoPath,
						Summary: fmt.Sprintf("Unconfirmed language file: %s", lang.Title), Screen: "knowledge", TargetID: lang.Path,
					})
				} else {
					for _, t := range lang.Terms {
						if strings.EqualFold(t.Status, "unconfirmed") {
							items = append(items, InboxItem{
								ID:       fmt.Sprintf("term:%s:%s:%s#%s", cid, view.RepoPath, lang.Path, t.Name),
								Category: "term", Severity: "warn", ClientID: cid, RepoPath: view.RepoPath,
								Summary: fmt.Sprintf("Unconfirmed term: %s (%s)", t.Name, lang.Name), Screen: "knowledge", TargetID: lang.Path,
							})
						}
					}
				}
			}
			for _, rf := range view.RawInbox {
				items = append(items, InboxItem{
					ID:       fmt.Sprintf("raw:%s:%s:%s", cid, view.RepoPath, rf.Path),
					Category: "raw", Severity: "info", ClientID: cid, RepoPath: view.RepoPath,
					Summary: fmt.Sprintf("Raw inbox file pending ingest: %s", rf.Name), Screen: "knowledge", TargetID: rf.Path,
				})
			}
		}
	}

	if reviews, err := s.ListBlindReviews(ctx, "", ""); err == nil {
		for _, rev := range reviews {
			if rev.Verdict == VerdictRequestChanges || rev.Verdict == VerdictNeedsHumanReview {
				items = append(items, InboxItem{
					ID: "review:" + rev.ID, Category: "review", Severity: "warn",
					ClientID: rev.ClientID, RepoPath: rev.RepoPath,
					Summary: fmt.Sprintf("Blind review %s (%s)", rev.Verdict, rev.TicketID),
					Screen:  "pipelines", TargetID: rev.ID,
				})
			}
		}
	}
	for _, w := range pendingWrites {
		items = append(items, InboxItem{
			ID: "write:" + w.ID, Category: "git_write", Severity: "warn",
			ClientID: w.ClientID, Summary: fmt.Sprintf("Pending git write: %s", w.Command),
			Screen: "overview", TargetID: w.ID,
		})
	}
	for i, bh := range blockedHosts {
		items = append(items, InboxItem{
			ID:       fmt.Sprintf("blocked:%s:%s:%d", bh.ClientID, bh.Target, i),
			Category: "blocked_host", Severity: "blocked",
			ClientID: bh.ClientID, Summary: fmt.Sprintf("Blocked host: %s (%s)", bh.Target, bh.Reason),
			Screen: "overview", TargetID: bh.Target,
		})
	}
	return items
}
