package acf

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
)

var (
	ErrDisallowedFlip = errors.New("status flip forbidden by ACF contract")
	ErrConflict       = errors.New("file changed on disk since it was loaded")
)

type FlipRequest struct {
	ClientID     string
	ClientRoot   string
	RepoPath     string
	NotePath     string // relative to repo root, e.g. acf-project/kb/decisions/ADR-001-foo.md
	Field        string // defaults to "status"
	NewStatus    string
	TermName     string // optional: confirm a specific term heading in a language file
	Approver     string
	ExpectedHash string // SHA-256 hex captured when the screen loaded
}

type FlipResult struct {
	Note     *KBNote `json:"note"`
	Conflict bool    `json:"conflict,omitempty"`
}

// FlipStatus applies a contract-allowed single-field status flip atomically and logs
// both applied and refused attempts to audit.Store (S-23).
func (s *Service) FlipStatus(ctx context.Context, req FlipRequest) (FlipResult, error) {
	auditFlip := func(outcome, reason string) {
		if s.audit == nil {
			return
		}
		_, _ = s.audit.Append(ctx, audit.Event{
			Kind:     audit.KindACFStatusFlip,
			ClientID: req.ClientID,
			Actor:    strings.TrimSpace(req.Approver),
			Summary:  fmt.Sprintf("status flip %s on %s: %s", outcome, req.NotePath, reason),
			Details: map[string]any{
				"outcome":    outcome,
				"repo_path":  req.RepoPath,
				"note_path":  req.NotePath,
				"field":      req.Field,
				"new_status": req.NewStatus,
				"term_name":  req.TermName,
				"reason":     reason,
			},
		})
	}

	field := strings.TrimSpace(req.Field)
	if field == "" {
		field = "status"
	}
	if field != "status" {
		auditFlip("refused", "non-status field forbidden")
		return FlipResult{}, fmt.Errorf("%w: field %q is not writable", ErrDisallowedFlip, field)
	}
	approver := strings.TrimSpace(req.Approver)
	if approver == "" {
		approver = "user"
	}
	newStatus := strings.TrimSpace(req.NewStatus)
	termName := strings.TrimSpace(req.TermName)
	if strings.ContainsAny(newStatus, "\r\n\x00\"") || strings.ContainsAny(approver, "\r\n\x00\"") || strings.ContainsAny(termName, "\r\n\x00") {
		auditFlip("refused", "control characters or quotes forbidden in status flip fields")
		return FlipResult{}, fmt.Errorf("%w: invalid characters in flip request", ErrDisallowedFlip)
	}
	canonRoot, repoDir, err := resolveConfinedRepo(req.ClientRoot, req.RepoPath)
	if err != nil {
		auditFlip("refused", err.Error())
		return FlipResult{}, fmt.Errorf("%w: %v", ErrDisallowedFlip, err)
	}
	_ = canonRoot

	spec, err := EmbeddedContract()
	if err != nil {
		return FlipResult{}, err
	}
	repoVer, hasVer, vErr := RepoACFVersion(req.ClientRoot, req.RepoPath)
	if vErr != nil {
		auditFlip("refused", "invalid acf/VERSION: "+vErr.Error())
		return FlipResult{}, fmt.Errorf("%w: %v", ErrDisallowedFlip, vErr)
	}
	if hasVer && !spec.IsKnownVersion(repoVer) {
		auditFlip("refused", "unknown ACF version is read-only: "+repoVer)
		return FlipResult{}, fmt.Errorf("%w: version %s", ErrReadOnlyRepo, repoVer)
	}

	cleanNote := strings.TrimSpace(req.NotePath)
	if cleanNote == "" || filepath.IsAbs(cleanNote) || strings.HasPrefix(cleanNote, "/") || strings.HasPrefix(cleanNote, "\\") || strings.ContainsRune(cleanNote, 0) || hasDotDot(cleanNote) {
		auditFlip("refused", "invalid or traversing note path")
		return FlipResult{}, fmt.Errorf("%w: invalid note path %q", ErrDisallowedFlip, req.NotePath)
	}
	noteSlash := filepath.ToSlash(filepath.Clean(cleanNote))

	kind, err := classifyWritableNote(spec, noteSlash)
	if err != nil {
		auditFlip("refused", err.Error())
		return FlipResult{}, err
	}
	switch kind {
	case "decision":
		if !spec.IsAllowedDecisionFlip(newStatus) {
			auditFlip("refused", fmt.Sprintf("disallowed decision status %q", newStatus))
			return FlipResult{}, fmt.Errorf("%w: decision status %q not allowed", ErrDisallowedFlip, newStatus)
		}
	case "language":
		if !spec.IsAllowedLanguageFlip(newStatus) {
			auditFlip("refused", fmt.Sprintf("disallowed language status %q", newStatus))
			return FlipResult{}, fmt.Errorf("%w: language status %q not allowed", ErrDisallowedFlip, newStatus)
		}
	}

	fullPath := filepath.Join(repoDir, filepath.FromSlash(noteSlash))
	if lfi, lErr := os.Lstat(fullPath); lErr != nil || lfi.Mode()&os.ModeSymlink != 0 {
		auditFlip("refused", "note path missing or is a symlink")
		return FlipResult{}, fmt.Errorf("%w: symlinks are not allowed for status flips", ErrDisallowedFlip)
	}
	resolved, info, ok, err := statConfined(repoDir, fullPath)
	if err != nil || !ok || !info.Mode().IsRegular() {
		reason := "note file missing or escaped repository root"
		if err != nil {
			reason = err.Error()
		}
		auditFlip("refused", reason)
		return FlipResult{}, fmt.Errorf("%w: %s", ErrDisallowedFlip, reason)
	}
	// Re-validate the resolved canonical path against writable contract globs (blocks intra-repo symlink escapes).
	relResolved, rErr := filepath.Rel(repoDir, resolved)
	if rErr != nil {
		auditFlip("refused", "cannot resolve relative path")
		return FlipResult{}, fmt.Errorf("%w: %v", ErrDisallowedFlip, rErr)
	}
	resolvedKind, kErr := classifyWritableNote(spec, filepath.ToSlash(relResolved))
	if kErr != nil || resolvedKind != kind {
		auditFlip("refused", "resolved path is outside writable ACF folders")
		return FlipResult{}, fmt.Errorf("%w: resolved path outside writable ACF folders", ErrDisallowedFlip)
	}

	raw, err := os.ReadFile(resolved)
	if err != nil {
		return FlipResult{}, err
	}
	sum := sha256.Sum256(raw)
	curHash := hex.EncodeToString(sum[:])
	if expected := strings.TrimSpace(req.ExpectedHash); expected != "" && expected != curHash {
		reloaded, _ := readNoteFile(repoDir, resolved, kind)
		if reloaded != nil && kind == "language" {
			reloaded.Terms = parseLanguageTerms(reloaded.Content)
		}
		auditFlip("conflict", "stale file hash")
		return FlipResult{Note: reloaded, Conflict: true}, ErrConflict
	}

	today := s.now().UTC().Format("2006-01-02")
	var updatedContent string
	if kind == "language" && termName != "" {
		updatedContent, err = applyTermStatusFlip(string(raw), termName, newStatus, today)
	} else {
		updatedContent, err = applyFrontmatterFlip(string(raw), newStatus, approver, today)
	}
	if err != nil {
		auditFlip("refused", err.Error())
		return FlipResult{}, err
	}

	dir := filepath.Dir(resolved)
	tmp, err := os.CreateTemp(dir, ".acf-flip-*.tmp")
	if err != nil {
		return FlipResult{}, err
	}
	tmpName := tmp.Name()
	_, wErr := tmp.WriteString(updatedContent)
	if err := errors.Join(tmp.Chmod(info.Mode().Perm()), wErr, tmp.Sync(), tmp.Close()); err != nil {
		_ = os.Remove(tmpName)
		return FlipResult{}, err
	}
	if err := os.Rename(tmpName, resolved); err != nil {
		_ = os.Remove(tmpName)
		return FlipResult{}, err
	}
	note, err := readNoteFile(repoDir, resolved, kind)
	if err == nil && note != nil && kind == "language" {
		note.Terms = parseLanguageTerms(note.Content)
	}
	auditFlip("applied", fmt.Sprintf("status -> %s", req.NewStatus))
	return FlipResult{Note: note}, err
}

func classifyWritableNote(spec ContractSpec, noteSlash string) (string, error) {
	for _, g := range spec.WritableDecisions.Globs {
		if matched, _ := filepath.Match(g, noteSlash); matched {
			return "decision", nil
		}
	}
	for _, g := range spec.WritableLanguage.Globs {
		if matched, _ := filepath.Match(g, noteSlash); matched {
			return "language", nil
		}
	}
	return "", fmt.Errorf("%w: %q is outside writable ACF folders", ErrDisallowedFlip, noteSlash)
}

func applyFrontmatterFlip(content, newStatus, approver, today string) (string, error) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return "", fmt.Errorf("%w: missing frontmatter", ErrDisallowedFlip)
	}
	lines := strings.Split(norm, "\n")
	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return "", fmt.Errorf("%w: unterminated frontmatter", ErrDisallowedFlip)
	}
	var sawStatus, sawApprover, sawUpdated bool
	statusVal := newStatus
	if strings.Contains(newStatus, "[[") {
		statusVal = `"` + newStatus + `"`
	}
	for i := 1; i < endIdx; i++ {
		k, _, ok := strings.Cut(lines[i], ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "status":
			lines[i] = "status: " + statusVal
			sawStatus = true
		case "approver":
			lines[i] = "approver: " + approver
			sawApprover = true
		case "updated":
			lines[i] = "updated: " + today
			sawUpdated = true
		}
	}
	if !sawStatus {
		return "", fmt.Errorf("%w: frontmatter missing status field", ErrDisallowedFlip)
	}
	extra := []string{}
	if !sawApprover {
		extra = append(extra, "approver: "+approver)
	}
	if !sawUpdated {
		extra = append(extra, "updated: "+today)
	}
	if len(extra) > 0 {
		lines = slices.Insert(lines, endIdx, extra...)
	}
	return strings.Join(lines, "\n"), nil
}

func applyTermStatusFlip(content, termName, newStatus, today string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inTarget := false
	changed := false
	for i, line := range lines {
		if m := termHeadingRe.FindStringSubmatch(line); len(m) == 2 {
			inTarget = strings.EqualFold(strings.TrimSpace(m[1]), strings.TrimSpace(termName))
			continue
		}
		if inTarget && termStatusRe.MatchString(strings.TrimSpace(line)) {
			lines[i] = "- **Status:** " + newStatus
			changed = true
			break
		}
	}
	if !changed {
		return "", fmt.Errorf("%w: term %q status line not found", ErrDisallowedFlip, termName)
	}
	// Best-effort bump frontmatter updated date.
	for i := 1; i < len(lines) && lines[i] != "---"; i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "updated:") {
			lines[i] = "updated: " + today
			break
		}
	}
	return strings.Join(lines, "\n"), nil
}

var _ = time.Now
