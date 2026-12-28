package acf

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var (
	wikilinkRe    = regexp.MustCompile(`\[\[([^\]]+)\]\]`)
	termHeadingRe = regexp.MustCompile(`^##\s+(.+)$`)
	termStatusRe  = regexp.MustCompile(`(?i)^-\s*\*\*Status:\*\*\s*(.+?)\s*$`)
)

type TermEntry struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type KBNote struct {
	Path        string            `json:"path"`
	Name        string            `json:"name"`
	Kind        string            `json:"kind"` // language | decision | architecture | index | retrospective | blueprint | ticket
	ID          string            `json:"id,omitempty"`
	Title       string            `json:"title"`
	Context     string            `json:"context,omitempty"`
	Level       string            `json:"level,omitempty"`
	Status      string            `json:"status"`
	Approver    string            `json:"approver,omitempty"`
	Updated     string            `json:"updated,omitempty"`
	SHA256      string            `json:"sha256"`
	Content     string            `json:"content"`
	Frontmatter map[string]string `json:"frontmatter,omitempty"`
	Links       []string          `json:"links,omitempty"`
	Terms       []TermEntry       `json:"terms,omitempty"`
}

type RawFile struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type UnreadableFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type BrokenLink struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type MetricRow struct {
	Week            string `json:"week"`
	JobType         string `json:"job_type"`
	PRsMerged       string `json:"prs_merged"`
	FirstPassRate   string `json:"first_pass_rate"`
	AvgReworkCycles string `json:"avg_rework_cycles"`
	AvgTokens       string `json:"avg_tokens"`
	AvgCostUSD      string `json:"avg_cost_usd"`
	BudgetBreaches  string `json:"budget_breaches"`
	AutonomyLevel   string `json:"autonomy_level"`
}

type TicketSummary struct {
	Path    string `json:"path"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Context string `json:"context,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Model   string `json:"model,omitempty"`
	Budget  string `json:"budget,omitempty"`
}

type RepoView struct {
	RepoPath         string           `json:"repo_path"`
	ACFInstalled     bool             `json:"acf_installed"`
	ACFVersion       string           `json:"acf_version,omitempty"`
	PinnedVersion    string           `json:"pinned_version"`
	ReadOnly         bool             `json:"read_only"`
	Warning          string           `json:"warning,omitempty"`
	KBLayout         string           `json:"kb_layout"` // acf-project/kb | kb | none
	LocalChecksFound bool             `json:"local_checks_found"`
	Fingerprint      string           `json:"fingerprint"`
	Index            *KBNote          `json:"index,omitempty"`
	Language         []KBNote         `json:"language"`
	Decisions        []KBNote         `json:"decisions"`
	Architecture     []KBNote         `json:"architecture"`
	RawInbox         []RawFile        `json:"raw_inbox"`
	SessionSyncDraft []KBNote         `json:"session_sync_drafts"`
	Blueprints       []KBNote         `json:"blueprints"`
	Tickets          []TicketSummary  `json:"tickets"`
	Retrospectives   []KBNote         `json:"retrospectives"`
	Metrics          []MetricRow      `json:"metrics"`
	BrokenLinks      []BrokenLink     `json:"broken_links"`
	UnreadableFiles  []UnreadableFile `json:"unreadable_files"`
}

// ReadRepo reads ACF repository files directly from disk according to acf/CONTRACT.md.
// No shadow copy is stored. Malformed files are listed in UnreadableFiles without failing.
func ReadRepo(clientRoot, repoRelPath string) (RepoView, error) {
	canonRoot, repoDir, err := resolveConfinedRepo(clientRoot, repoRelPath)
	if err != nil {
		return RepoView{}, err
	}
	spec, err := EmbeddedContract()
	if err != nil {
		return RepoView{}, err
	}
	pinned := PinnedVersion()
	view := RepoView{
		RepoPath:         normalizeRepoPath(repoRelPath),
		PinnedVersion:    pinned,
		KBLayout:         "none",
		Language:         []KBNote{},
		Decisions:        []KBNote{},
		Architecture:     []KBNote{},
		RawInbox:         []RawFile{},
		SessionSyncDraft: []KBNote{},
		Blueprints:       []KBNote{},
		Tickets:          []TicketSummary{},
		Retrospectives:   []KBNote{},
		Metrics:          []MetricRow{},
		BrokenLinks:      []BrokenLink{},
		UnreadableFiles:  []UnreadableFile{},
	}

	repoVer, hasVer, vErr := RepoACFVersion(canonRoot, repoRelPath)
	if vErr != nil {
		view.ReadOnly = true
		view.Warning = fmt.Sprintf("Could not read acf/VERSION safely (%v); screens are read-only.", vErr)
	} else {
		view.ACFInstalled = hasVer
		view.ACFVersion = repoVer
		if hasVer && !spec.IsKnownVersion(repoVer) {
			view.ReadOnly = true
			if CompareSemver(repoVer, pinned) > 0 {
				view.Warning = fmt.Sprintf("Repository uses unknown/newer ACF version %s (factory supports %s); screens are read-only.", repoVer, strings.Join(spec.Versions, ", "))
			} else {
				view.Warning = fmt.Sprintf("Repository uses older ACF version %s; reading with %s read-only compatibility fallback.", repoVer, pinned)
			}
		}
	}

	if _, err := os.Stat(filepath.Join(repoDir, "acf-project", "local-checks.sh")); err == nil {
		view.LocalChecksFound = true
	}

	kbDir := ""
	switch {
	case isDir(filepath.Join(repoDir, "acf-project", "kb")):
		kbDir = filepath.Join(repoDir, "acf-project", "kb")
		view.KBLayout = "acf-project/kb"
	case isDir(filepath.Join(repoDir, "kb")):
		kbDir = filepath.Join(repoDir, "kb")
		view.KBLayout = "kb"
	}

	noteNames := map[string]bool{}
	allNotes := []*KBNote{}
	if kbDir != "" {
		if idxNote, err := readNoteFile(repoDir, filepath.Join(kbDir, "INDEX.md"), "index"); err == nil && idxNote != nil {
			view.Index = idxNote
			noteNames[idxNote.Name] = true
		}
		readNotes := func(sub, kind string, validFn func(string) bool) []KBNote {
			dir := filepath.Join(kbDir, sub)
			entries, err := os.ReadDir(dir)
			if err != nil {
				return []KBNote{}
			}
			out := []KBNote{}
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
					continue
				}
				full := filepath.Join(dir, e.Name())
				rel, _ := filepath.Rel(repoDir, full)
				relSlash := filepath.ToSlash(rel)
				note, rErr := readNoteFile(repoDir, full, kind)
				if rErr != nil {
					view.UnreadableFiles = append(view.UnreadableFiles, UnreadableFile{Path: relSlash, Reason: rErr.Error()})
					continue
				}
				if note.Status == "" || !validFn(note.Status) {
					view.UnreadableFiles = append(view.UnreadableFiles, UnreadableFile{
						Path:   relSlash,
						Reason: fmt.Sprintf("unknown status %q for %s note", note.Status, kind),
					})
					continue
				}
				if kind == "language" {
					note.Terms = parseLanguageTerms(note.Content)
				}
				out = append(out, *note)
				noteNames[note.Name] = true
				nCopy := *note
				allNotes = append(allNotes, &nCopy)
				if strings.EqualFold(note.Status, "unconfirmed") || strings.EqualFold(note.Status, "Proposed") {
					view.SessionSyncDraft = append(view.SessionSyncDraft, *note)
				}
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
			return out
		}
		view.Language = readNotes("language", "language", spec.IsAllowedLanguageStatus)
		view.Decisions = readNotes("decisions", "decision", spec.IsValidDecisionStatus)
		view.Architecture = readNotes("architecture", "architecture", spec.IsAllowedArchStatus)

		rawDir := filepath.Join(kbDir, "raw")
		if resolvedRaw, rawInfo, ok, rErr := statConfined(repoDir, rawDir); rErr == nil && ok && rawInfo.IsDir() {
			if entries, err := os.ReadDir(resolvedRaw); err == nil {
				for _, e := range entries {
					if e.IsDir() || e.Name() == ".gitkeep" || strings.HasPrefix(e.Name(), ".") {
						continue
					}
					info, err := e.Info()
					if err != nil {
						continue
					}
					rel, _ := filepath.Rel(repoDir, filepath.Join(rawDir, e.Name()))
					view.RawInbox = append(view.RawInbox, RawFile{Name: e.Name(), Path: filepath.ToSlash(rel), Size: info.Size()})
				}
			}
		}
	}

	// Blueprints & tickets.
	bpDir := filepath.Join(repoDir, "acf-project", "blueprints")
	if entries, err := os.ReadDir(bpDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			if n, err := readNoteFile(repoDir, filepath.Join(bpDir, e.Name()), "blueprint"); err == nil && n != nil {
				view.Blueprints = append(view.Blueprints, *n)
				noteNames[n.Name] = true
			}
		}
	}
	for _, tDir := range []string{filepath.Join(bpDir, "tickets"), filepath.Join(repoDir, "acf-project", "tickets")} {
		entries, err := os.ReadDir(tDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			if n, err := readNoteFile(repoDir, filepath.Join(tDir, e.Name()), "ticket"); err == nil && n != nil {
				view.Tickets = append(view.Tickets, summarizeTicket(*n))
				noteNames[n.Name] = true
			}
		}
	}
	sort.Slice(view.Tickets, func(i, j int) bool { return view.Tickets[i].ID < view.Tickets[j].ID })

	// Retrospectives.
	retroDir := filepath.Join(repoDir, "acf-project", "retrospectives")
	if entries, err := os.ReadDir(retroDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			if n, err := readNoteFile(repoDir, filepath.Join(retroDir, e.Name()), "retrospective"); err == nil && n != nil {
				view.Retrospectives = append(view.Retrospectives, *n)
			}
		}
	}

	// Metrics table (confined against symlink escapes).
	metricsPath := filepath.Join(repoDir, "acf-project", "metrics.md")
	if resolvedMetrics, mInfo, ok, mErr := statConfined(repoDir, metricsPath); mErr == nil && ok && mInfo.Mode().IsRegular() {
		if b, err := os.ReadFile(resolvedMetrics); err == nil {
			view.Metrics = ParseMetricsMarkdown(string(b))
		}
	}

	// Check wikilinks (supports cross-repo [[other-repo:note]] within clientRoot).
	siblingNotes := collectSiblingNoteNames(canonRoot, repoDir)
	for _, n := range allNotes {
		for _, target := range n.Links {
			if strings.Contains(target, ":") {
				repoPart, notePart, _ := strings.Cut(target, ":")
				if !siblingNotes[repoPart][notePart] {
					view.BrokenLinks = append(view.BrokenLinks, BrokenLink{Source: n.Path, Target: target})
				}
				continue
			}
			if !noteNames[target] {
				view.BrokenLinks = append(view.BrokenLinks, BrokenLink{Source: n.Path, Target: target})
			}
		}
	}
	fp, _ := RepoFingerprint(canonRoot, repoRelPath)
	view.Fingerprint = fp
	return view, nil
}

// RepoFingerprint returns a lightweight stat-based hash for live UI refresh.
func RepoFingerprint(clientRoot, repoRelPath string) (string, error) {
	_, repoDir, err := resolveConfinedRepo(clientRoot, repoRelPath)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, sub := range []string{"acf/VERSION", "acf-project/kb", "kb", "acf-project/blueprints", "acf-project/tickets", "acf-project/metrics.md", "acf-project/retrospectives"} {
		target := filepath.Join(repoDir, sub)
		info, err := os.Stat(target)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			fmt.Fprintf(h, "%s:%d:%d\n", sub, info.Size(), info.ModTime().UnixNano())
			continue
		}
		_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil || d.IsDir() {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(repoDir, p)
			fmt.Fprintf(h, "%s:%d:%d\n", filepath.ToSlash(rel), fi.Size(), fi.ModTime().UnixNano())
			return nil
		})
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

func readNoteFile(repoDir, fullPath, kind string) (*KBNote, error) {
	resolved, info, ok, err := statConfined(repoDir, fullPath)
	if err != nil || !ok || !info.Mode().IsRegular() {
		return nil, err
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return nil, err
	}
	content := string(raw)
	sum := sha256.Sum256(raw)
	rel, _ := filepath.Rel(repoDir, fullPath)
	base := strings.TrimSuffix(filepath.Base(fullPath), ".md")

	fm, fmErr := parseFrontmatter(content)
	if fmErr != nil && (kind == "language" || kind == "decision" || kind == "architecture") {
		return nil, fmErr
	}
	note := &KBNote{
		Path:        filepath.ToSlash(rel),
		Name:        base,
		Kind:        kind,
		ID:          fm["id"],
		Title:       extractTitle(content, base),
		Context:     fm["context"],
		Level:       fm["level"],
		Status:      fm["status"],
		Approver:    fm["approver"],
		Updated:     fm["updated"],
		SHA256:      hex.EncodeToString(sum[:]),
		Content:     content,
		Frontmatter: fm,
		Links:       extractWikilinks(content),
	}
	return note, nil
}

func parseFrontmatter(content string) (map[string]string, error) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return nil, fmt.Errorf("missing YAML frontmatter")
	}
	rest := norm[4:]
	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		if strings.HasSuffix(rest, "\n---") {
			end = len(rest) - 4
		} else {
			return nil, fmt.Errorf("unterminated YAML frontmatter")
		}
	}
	block := rest[:end]
	out := map[string]string{}
	for _, line := range strings.Split(block, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		k, v, ok := strings.Cut(t, ":")
		if !ok {
			return nil, fmt.Errorf("malformed frontmatter line %q", t)
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if idx := strings.Index(val, " #"); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
		val = strings.Trim(val, `"'`)
		out[key] = val
	}
	return out, nil
}

func parseLanguageTerms(content string) []TermEntry {
	var out []TermEntry
	var curName string
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if m := termHeadingRe.FindStringSubmatch(line); len(m) == 2 {
			name := strings.TrimSpace(m[1])
			if strings.EqualFold(name, "Context boundaries") {
				curName = ""
			} else {
				curName = name
			}
			continue
		}
		if curName != "" {
			if m := termStatusRe.FindStringSubmatch(strings.TrimSpace(line)); len(m) == 2 {
				out = append(out, TermEntry{Name: curName, Status: strings.TrimSpace(m[1])})
				curName = ""
			}
		}
	}
	return out
}

func extractTitle(content, fallback string) string {
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "# "))
		}
	}
	return fallback
}

func extractWikilinks(content string) []string {
	matches := wikilinkRe.FindAllStringSubmatch(content, -1)
	seen := map[string]bool{}
	var out []string
	for _, m := range matches {
		raw := m[1]
		target := strings.SplitN(strings.SplitN(raw, "|", 2)[0], "#", 2)[0]
		target = strings.TrimSpace(target)
		if target == "" || strings.HasPrefix(target, "<") || target == "wikilinks" || seen[target] {
			continue
		}
		seen[target] = true
		out = append(out, target)
	}
	return out
}

func collectSiblingNoteNames(canonRoot, curRepo string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	entries, err := os.ReadDir(canonRoot)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(canonRoot, e.Name())
		if dir == curRepo {
			continue
		}
		names := map[string]bool{}
		for _, kbRel := range []string{"acf-project/kb", "kb"} {
			base := filepath.Join(dir, kbRel)
			if !isDir(base) {
				continue
			}
			_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, wErr error) error {
				if wErr == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".md") {
					names[strings.TrimSuffix(d.Name(), ".md")] = true
				}
				return nil
			})
		}
		if len(names) > 0 {
			out[e.Name()] = names
		}
	}
	return out
}

func summarizeTicket(n KBNote) TicketSummary {
	ts := TicketSummary{Path: n.Path, ID: n.Name, Title: n.Title, State: "ready"}
	if idx := strings.IndexByte(n.Name, '-'); idx > 0 {
		parts := strings.Split(n.Name, "-")
		if len(parts) >= 2 && (parts[0] == "T" || parts[0] == "SPIKE") {
			ts.ID = parts[0] + "-" + parts[1]
		}
	}
	for _, line := range strings.Split(n.Content, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "- Bounded context:"):
			ts.Context = strings.TrimSpace(strings.TrimPrefix(t, "- Bounded context:"))
		case strings.HasPrefix(t, "- Repo:"):
			ts.Repo = strings.TrimSpace(strings.TrimPrefix(t, "- Repo:"))
		case strings.HasPrefix(t, "- Max tokens:"):
			ts.Budget = strings.TrimSpace(strings.TrimPrefix(t, "- Max tokens:"))
		case strings.HasPrefix(t, "- Model:"):
			ts.Model = strings.TrimSpace(strings.TrimPrefix(t, "- Model:"))
		case strings.HasPrefix(t, "- Status:"):
			st := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t, "- Status:")))
			if st != "" {
				ts.State = st
			}
		}
	}
	if strings.Contains(n.Content, "- [x]") && !strings.Contains(n.Content, "- [ ]") {
		ts.State = "done"
	} else if slices.Contains([]string{"in_progress", "done", "blocked"}, ts.State) {
		// keep explicit state
	}
	return ts
}

func ParseMetricsMarkdown(md string) []MetricRow {
	var rows []MetricRow
	for _, line := range strings.Split(md, "\n") {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, "|") || strings.Contains(t, "---") || strings.Contains(t, "Job type") {
			continue
		}
		parts := strings.Split(strings.Trim(t, "|"), "|")
		if len(parts) < 11 {
			continue
		}
		trim := func(i int) string { return strings.TrimSpace(parts[i]) }
		rows = append(rows, MetricRow{
			Week:            trim(0),
			JobType:         trim(1),
			PRsMerged:       trim(2),
			FirstPassRate:   trim(3),
			AvgReworkCycles: trim(4),
			AvgTokens:       trim(7),
			AvgCostUSD:      trim(8),
			BudgetBreaches:  trim(9),
			AutonomyLevel:   trim(10),
		})
	}
	return rows
}

func normalizeRepoPath(p string) string {
	t := strings.TrimSpace(p)
	if t == "" {
		return "."
	}
	return filepath.ToSlash(filepath.Clean(t))
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
