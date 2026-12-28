package sessions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const worktreesDirName = ".worktrees"

var ticketIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
var staticGitFlags = []string{
	"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.sshCommand=false",
	"-c", "core.gitProxy=", "-c", "core.askPass=", "-c", "core.alternateRefsCommand=",
	"-c", "uploadpack.packObjectsHook=", "-c", "gpg.program=false", "-c", "gpg.ssh.program=false",
	"-c", "gpg.x509.program=false", "-c", "fetch.recurseSubmodules=false", "-c", "push.followTags=false",
	"-c", "push.recurseSubmodules=no", "-c", "push.gpgSign=false", "-c", "filter.*.clean=",
	"-c", "filter.*.smudge=", "-c", "diff.external=", "-c", "credential.helper=",
	"-c", "core.pager=cat", "-c", "core.editor=false", "-c", "sequence.editor=false",
	"-c", "protocol.ext.allow=never", "-c", "pull.twohead=ort", "-c", "pull.octopus=octopus",
}
var (
	wtForbiddenCfgPrefixes = []string{"include.", "includeif.", "url.", "credential.", "gpg.", "submodule.", "protocol.", "remotes.", "filter."}
	wtForbiddenCfgKeys     = []string{"core.gitproxy", "core.askpass", "core.alternaterefscommand", "uploadpack.packobjectshook", "core.editor", "sequence.editor", "core.worktree", "pull.twohead", "pull.octopus"}
)

// WorktreeInfo describes a git worktree located inside a client root.
type WorktreeInfo struct {
	Path     string `json:"path"`
	RelPath  string `json:"rel_path"`
	Branch   string `json:"branch,omitempty"`
	TicketID string `json:"ticket_id,omitempty"`
}

// CreateWorktree creates or attaches a ticket worktree inside clientRoot.
func CreateWorktree(ctx context.Context, clientRoot, repoRelPath, ticketID, branchName string) (WorktreeInfo, error) {
	canonicalRoot, repoPath, err := resolveClientRepo(ctx, clientRoot, repoRelPath)
	if err != nil {
		return WorktreeInfo{}, err
	}
	if !ticketIDPattern.MatchString(ticketID) {
		return WorktreeInfo{}, fmt.Errorf("%w: invalid ticket ID %q", ErrInvalidRequest, ticketID)
	}
	if err := validateBranchName(branchName); err != nil {
		return WorktreeInfo{}, err
	}
	repoWorktreesDir, err := ensureWorktreesDir(canonicalRoot, repoPath)
	if err != nil {
		return WorktreeInfo{}, err
	}
	wtPath := filepath.Join(repoWorktreesDir, ticketID)
	if _, err := os.Lstat(wtPath); !errors.Is(err, os.ErrNotExist) {
		return WorktreeInfo{}, fmt.Errorf("%w: worktree path %q unavailable", ErrInvalidRequest, wtPath)
	}
	args := []string{"worktree", "add", "-b", branchName, "--", wtPath}
	if _, err := execGit(ctx, canonicalRoot, repoPath, "show-ref", "--verify", "--quiet", "refs/heads/"+branchName); err == nil {
		args = []string{"worktree", "add", "--", wtPath, branchName}
	} else if exitErr := (*exec.ExitError)(nil); !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return WorktreeInfo{}, fmt.Errorf("check local branch %q: %w", branchName, err)
	}
	if _, err := execGit(ctx, canonicalRoot, repoPath, args...); err != nil {
		return WorktreeInfo{}, fmt.Errorf("create worktree: %w", err)
	}
	resolvedWT, relWT, err := verifyContainedDir(canonicalRoot, wtPath)
	if err != nil {
		_, _ = execGit(ctx, canonicalRoot, repoPath, "worktree", "remove", "--force", "--", wtPath)
		return WorktreeInfo{}, err
	}
	if err := relativizeWorktreeGitFile(canonicalRoot, resolvedWT); err != nil {
		_, _ = execGit(ctx, canonicalRoot, repoPath, "worktree", "remove", "--force", "--", wtPath)
		return WorktreeInfo{}, err
	}
	return WorktreeInfo{Path: resolvedWT, RelPath: filepath.ToSlash(relWT), Branch: branchName, TicketID: ticketID}, nil
}

// relativizeWorktreeGitFile rewrites a worktree's .git file from a host absolute
// gitdir path to a relative path inside canonicalRoot so git works inside the
// session container mounted at /work.
func relativizeWorktreeGitFile(canonicalRoot, resolvedWT string) error {
	dotGit := filepath.Join(resolvedWT, ".git")
	fi, err := os.Lstat(dotGit)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: worktree .git must be a regular non-symlink file", ErrInvalidRequest)
	}
	raw, err := os.ReadFile(dotGit)
	if err != nil {
		return fmt.Errorf("read worktree .git: %w", err)
	}
	line := strings.TrimSpace(string(raw))
	target, ok := strings.CutPrefix(line, "gitdir: ")
	if !ok || strings.TrimSpace(target) == "" {
		return fmt.Errorf("%w: unexpected worktree .git contents", ErrInvalidRequest)
	}
	target = strings.TrimSpace(target)
	if !filepath.IsAbs(target) {
		target = filepath.Join(resolvedWT, target)
	}
	resolvedGitDir, _, err := verifyContainedDir(canonicalRoot, target)
	if err != nil {
		return fmt.Errorf("%w: worktree gitdir escapes client root: %v", ErrInvalidRequest, err)
	}
	relGitDir, err := filepath.Rel(resolvedWT, resolvedGitDir)
	if err != nil || relGitDir == "" || relGitDir == "." {
		return fmt.Errorf("%w: invalid relative worktree gitdir", ErrInvalidRequest)
	}
	content := []byte("gitdir: " + filepath.ToSlash(relGitDir) + "\n")
	tmpFile, err := os.CreateTemp(resolvedWT, ".git.tmp-*")
	if err != nil {
		return fmt.Errorf("create temp .git: %w", err)
	}
	tmpPath := tmpFile.Name()
	if _, wErr := tmpFile.Write(content); wErr != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp .git: %w", wErr)
	}
	if err := errors.Join(tmpFile.Chmod(0o644), tmpFile.Close()); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("finalize temp .git: %w", err)
	}
	if err := os.Rename(tmpPath, dotGit); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace worktree .git: %w", err)
	}
	return nil
}

// RemoveWorktree removes a worktree inside clientRoot and prunes stale metadata.
func RemoveWorktree(ctx context.Context, clientRoot, repoRelPath, worktreePath string, force bool) error {
	canonicalRoot, repoPath, err := resolveClientRepo(ctx, clientRoot, repoRelPath)
	if err != nil {
		return err
	}
	targetWT, err := resolveWorktreeTarget(canonicalRoot, repoPath, worktreePath)
	if err != nil {
		return err
	}
	if _, statErr := os.Lstat(targetWT); statErr == nil {
		args := []string{"worktree", "remove"}
		if force {
			args = append(args, "--force")
		}
		if _, err := execGit(ctx, canonicalRoot, repoPath, append(args, "--", targetWT)...); err != nil {
			return fmt.Errorf("remove worktree: %w", err)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("%w: stat worktree %q: %v", ErrInvalidRequest, worktreePath, statErr)
	}
	if _, err := execGit(ctx, canonicalRoot, repoPath, "worktree", "prune"); err != nil {
		return fmt.Errorf("prune worktrees: %w", err)
	}
	return nil
}

// ListWorktrees lists git worktrees for the repository that reside inside clientRoot.
func ListWorktrees(ctx context.Context, clientRoot, repoRelPath string) ([]WorktreeInfo, error) {
	canonicalRoot, repoPath, err := resolveClientRepo(ctx, clientRoot, repoRelPath)
	if err != nil {
		return nil, err
	}
	out, err := execGit(ctx, canonicalRoot, repoPath, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", err)
	}
	return parseWorktreeList(out, canonicalRoot, filepath.Join(canonicalRoot, worktreesDirName, repoSlug(canonicalRoot, repoPath))), nil
}

func resolveClientRepo(ctx context.Context, clientRoot, repoRelPath string) (canonicalRoot, repoPath string, err error) {
	rawRoot := strings.TrimSpace(clientRoot)
	linfo, err := os.Lstat(filepath.Clean(rawRoot))
	if rawRoot == "" || err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.IsDir() {
		return "", "", fmt.Errorf("%w: client root %q must be an existing non-symlink directory", ErrInvalidRequest, clientRoot)
	}
	if canonicalRoot, err = filepath.EvalSymlinks(filepath.Clean(rawRoot)); err != nil {
		return "", "", fmt.Errorf("%w: resolve client root %q: %v", ErrInvalidRequest, clientRoot, err)
	}
	repoPath = canonicalRoot
	if rawRepo := strings.TrimSpace(repoRelPath); rawRepo != "" && rawRepo != "." {
		if err := validateRelInput(rawRepo, "repo path"); err != nil {
			return "", "", err
		}
		if repoPath, _, err = verifyContainedDir(canonicalRoot, filepath.Join(canonicalRoot, rawRepo)); err != nil {
			return "", "", err
		}
	}
	return canonicalRoot, repoPath, verifyGitRepoContainment(ctx, canonicalRoot, repoPath)
}

func verifyGitRepoContainment(ctx context.Context, canonicalRoot, repoPath string) error {
	gitMeta := filepath.Join(repoPath, ".git")
	if glinfo, err := os.Lstat(gitMeta); err == nil {
		target := ""
		if glinfo.Mode()&os.ModeSymlink != 0 {
			target = gitMeta
		} else if glinfo.Mode().IsRegular() {
			data, err := os.ReadFile(gitMeta)
			raw, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
			if err != nil || !ok {
				return fmt.Errorf("%w: invalid .git file", ErrInvalidRequest)
			}
			if target = strings.TrimSpace(raw); !filepath.IsAbs(target) {
				target = filepath.Join(repoPath, target)
			}
		}
		if target != "" {
			if r, err := filepath.EvalSymlinks(target); err != nil || !contained(canonicalRoot, r) {
				return fmt.Errorf("%w: .git target escapes client root", ErrInvalidRequest)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: stat .git: %v", ErrInvalidRequest, err)
	}
	out, err := execGit(ctx, canonicalRoot, repoPath, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("%w: not a valid git repository inside client root: %v", ErrInvalidRequest, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return fmt.Errorf("%w: unexpected rev-parse output", ErrInvalidRequest)
	}
	resolvedDirs := make([]string, 2)
	for i, line := range lines {
		r, err := filepath.EvalSymlinks(strings.TrimSpace(line))
		if err != nil || !contained(canonicalRoot, r) {
			return fmt.Errorf("%w: git directory escapes client root", ErrInvalidRequest)
		}
		resolvedDirs[i] = r
	}
	for _, dir := range resolvedDirs {
		if err := wtRejectSymlinks(dir); err != nil {
			return err
		}
		for _, sub := range []string{"remotes", "branches"} {
			p := filepath.Join(dir, sub)
			if fi, err := os.Lstat(p); err == nil {
				if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
					return fmt.Errorf("%w: forbidden legacy %s dir", ErrInvalidRequest, sub)
				}
				if entries, rerr := os.ReadDir(p); rerr != nil || len(entries) > 0 {
					return fmt.Errorf("%w: forbidden legacy %s dir", ErrInvalidRequest, sub)
				}
			}
		}
		if err := wtVerifyAlternates(canonicalRoot, filepath.Join(dir, "objects"), 0, map[string]bool{}); err != nil {
			return err
		}
	}
	for _, cfg := range []string{filepath.Join(resolvedDirs[1], "config"), filepath.Join(resolvedDirs[0], "config.worktree")} {
		if err := verifyGitConfigFile(ctx, canonicalRoot, cfg); err != nil {
			return err
		}
	}
	return verifyGitWorktreesDir(ctx, canonicalRoot, resolvedDirs[1])
}

func wtRejectSymlinks(root string) error {
	return filepath.WalkDir(root, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return fmt.Errorf("%w: walk %s: %v", ErrInvalidRequest, filepath.Base(p), werr)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink not allowed inside git metadata: %s", ErrInvalidRequest, filepath.Base(p))
		}
		return nil
	})
}

func wtVerifyAlternates(canonicalRoot, objDir string, depth int, visited map[string]bool) error {
	if depth > 5 {
		return fmt.Errorf("%w: git alternates depth exceeded", ErrInvalidRequest)
	}
	fi, err := os.Lstat(objDir)
	if err != nil {
		if depth == 0 && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%w: stat objects: %v", ErrInvalidRequest, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: symlinked objects dir not allowed", ErrInvalidRequest)
	}
	resolved, err := filepath.EvalSymlinks(objDir)
	if err != nil || !contained(canonicalRoot, resolved) {
		return fmt.Errorf("%w: git objects directory escapes client root", ErrInvalidRequest)
	}
	if visited[resolved] {
		return nil
	}
	visited[resolved] = true
	altPath := filepath.Join(resolved, "info", "alternates")
	if _, err := os.Lstat(altPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	resAlt, err := filepath.EvalSymlinks(altPath)
	if err != nil || !contained(canonicalRoot, resAlt) {
		return fmt.Errorf("%w: git alternates file escapes client root", ErrInvalidRequest)
	}
	data, err := os.ReadFile(resAlt)
	if err != nil {
		return fmt.Errorf("%w: read alternates: %v", ErrInvalidRequest, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.ContainsAny(line, "\"\\") || slices.Contains(strings.Split(filepath.ToSlash(line), "/"), "..") {
			return fmt.Errorf("%w: invalid git alternates entry %q", ErrInvalidRequest, line)
		}
		next := line
		if !filepath.IsAbs(next) {
			next = filepath.Join(resolved, next)
		}
		if err := wtVerifyAlternates(canonicalRoot, next, depth+1, visited); err != nil {
			return err
		}
	}
	return nil
}

func verifyGitConfigFile(ctx context.Context, canonicalRoot, cfgPath string) error {
	if _, err := os.Lstat(cfgPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(cfgPath)
	if err != nil || !contained(canonicalRoot, resolved) {
		return fmt.Errorf("%w: git config escapes client root", ErrInvalidRequest)
	}
	out, err := execGit(ctx, canonicalRoot, filepath.Dir(resolved), "config", "--file", resolved, "--list", "-z")
	if err != nil {
		return fmt.Errorf("%w: inspect git config: %v", ErrInvalidRequest, err)
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		key, _, _ := strings.Cut(rec, "\n")
		lowKey := strings.ToLower(key)
		if strings.ContainsRune(key, '=') ||
			slices.Contains(wtForbiddenCfgKeys, lowKey) ||
			slices.ContainsFunc(wtForbiddenCfgPrefixes, func(p string) bool { return strings.HasPrefix(lowKey, p) }) ||
			(strings.HasPrefix(lowKey, "remote.") && (strings.HasSuffix(lowKey, ".uploadpack") || strings.HasSuffix(lowKey, ".receivepack") || strings.HasSuffix(lowKey, ".vcs") || strings.HasSuffix(lowKey, ".pushurl"))) ||
			(strings.HasPrefix(lowKey, "branch.") && strings.HasSuffix(lowKey, ".mergeoptions")) ||
			(strings.HasPrefix(lowKey, "merge.") && strings.HasSuffix(lowKey, ".driver")) ||
			(strings.HasPrefix(lowKey, "diff.") && (strings.HasSuffix(lowKey, ".textconv") || strings.HasSuffix(lowKey, ".command") || strings.HasSuffix(lowKey, ".external"))) {
			return fmt.Errorf("%w: disallowed git config key %q", ErrInvalidRequest, key)
		}
	}
	return nil
}

func verifyGitWorktreesDir(ctx context.Context, canonicalRoot, commonDir string) error {
	resolvedAdmin, exists, err := verifyNonSymlinkDir(canonicalRoot, filepath.Join(commonDir, "worktrees"))
	if err != nil || !exists {
		return err
	}
	entries, err := os.ReadDir(resolvedAdmin)
	if err != nil {
		return fmt.Errorf("%w: read git worktrees dir: %v", ErrInvalidRequest, err)
	}
	for _, ent := range entries {
		if ent.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink entry in git worktrees dir", ErrInvalidRequest)
		}
		r, err := filepath.EvalSymlinks(filepath.Join(resolvedAdmin, ent.Name()))
		if err != nil || !contained(canonicalRoot, r) {
			return fmt.Errorf("%w: git worktree metadata escapes client root", ErrInvalidRequest)
		}
		if err := verifyGitConfigFile(ctx, canonicalRoot, filepath.Join(r, "config.worktree")); err != nil {
			return err
		}
	}
	return nil
}

func verifyNonSymlinkDir(canonicalRoot, dir string) (string, bool, error) {
	if linfo, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	} else if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.IsDir() {
		return "", false, fmt.Errorf("%w: %q must be a non-symlink directory", ErrInvalidRequest, dir)
	}
	resolved, _, err := verifyContainedDir(canonicalRoot, dir)
	return resolved, err == nil, err
}

func validateRelInput(raw, label string) error {
	if strings.ContainsRune(raw, 0) || filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") ||
		slices.Contains(strings.Split(filepath.ToSlash(raw), "/"), "..") {
		return fmt.Errorf("%w: %s %q must be a safe relative path", ErrInvalidRequest, label, raw)
	}
	return nil
}

func verifyContainedDir(canonicalRoot, candidate string) (resolved, rel string, err error) {
	if resolved, err = filepath.EvalSymlinks(candidate); err != nil {
		return "", "", fmt.Errorf("%w: resolve path %q: %v", ErrInvalidRequest, candidate, err)
	}
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
		return "", "", fmt.Errorf("%w: path %q is not a directory", ErrInvalidRequest, candidate)
	}
	rel, ok := containedRel(canonicalRoot, resolved)
	if !ok {
		return "", "", fmt.Errorf("%w: path %q escapes client root", ErrInvalidRequest, candidate)
	}
	return resolved, rel, nil
}

func containedRel(canonicalRoot, target string) (string, bool) {
	rel, err := filepath.Rel(canonicalRoot, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

func contained(canonicalRoot, target string) bool {
	_, ok := containedRel(canonicalRoot, target)
	return ok
}

func validateBranchName(branch string) error {
	if branch == "" || strings.TrimSpace(branch) != branch || branch == "@" ||
		strings.EqualFold(branch, "main") || strings.EqualFold(branch, "master") || strings.EqualFold(branch, "HEAD") ||
		strings.HasPrefix(branch, "refs/") || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "/") ||
		strings.HasSuffix(branch, "/") || strings.HasPrefix(branch, ".") || strings.HasSuffix(branch, ".") ||
		strings.HasSuffix(branch, ".lock") || strings.Contains(branch, ".lock/") || strings.Contains(branch, "..") || strings.Contains(branch, "//") ||
		strings.Contains(branch, "@{") || strings.Contains(branch, "/.") ||
		strings.ContainsFunc(branch, func(r rune) bool { return r <= 0x20 || r == 0x7f || strings.ContainsRune("~^:?*[\\", r) }) {
		return fmt.Errorf("%w: invalid branch name %q", ErrInvalidRequest, branch)
	}
	return nil
}

func repoSlug(canonicalRoot, repoPath string) string {
	if rel, err := filepath.Rel(canonicalRoot, repoPath); err == nil && rel != "." {
		return strings.ReplaceAll(filepath.ToSlash(rel), "/", "--")
	}
	return "_root"
}

func ensureWorktreesDir(canonicalRoot, repoPath string) (string, error) {
	wtRoot := filepath.Join(canonicalRoot, worktreesDirName)
	repoWTDir := filepath.Join(wtRoot, repoSlug(canonicalRoot, repoPath))
	for _, dir := range []string{wtRoot, repoWTDir} {
		if _, _, err := verifyNonSymlinkDir(canonicalRoot, dir); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(repoWTDir, 0o755); err != nil {
		return "", fmt.Errorf("create worktrees directory: %w", err)
	}
	resolved, _, err := verifyContainedDir(canonicalRoot, repoWTDir)
	return resolved, err
}

func resolveWorktreeTarget(canonicalRoot, repoPath, worktreePath string) (string, error) {
	raw := strings.TrimSpace(worktreePath)
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w: worktree path is required", ErrInvalidRequest)
	}
	candidate := filepath.Clean(raw)
	if !filepath.IsAbs(raw) {
		if err := validateRelInput(raw, "worktree path"); err != nil {
			return "", err
		}
		candidate = filepath.Join(canonicalRoot, raw)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if errors.Is(err, os.ErrNotExist) {
		if _, lerr := os.Lstat(candidate); errors.Is(lerr, os.ErrNotExist) {
			if parent, perr := filepath.EvalSymlinks(filepath.Dir(candidate)); perr == nil {
				resolved, err = filepath.Join(parent, filepath.Base(candidate)), nil
			}
		}
	}
	if err != nil || !contained(canonicalRoot, resolved) || resolved == canonicalRoot || resolved == repoPath {
		return "", fmt.Errorf("%w: invalid or escaping worktree path %q", ErrInvalidRequest, worktreePath)
	}
	return resolved, nil
}

func parseWorktreeList(out []byte, canonicalRoot, repoWorktreesDir string) []WorktreeInfo {
	var result []WorktreeInfo
	for _, rec := range bytes.Split(out, []byte{0, 0}) {
		var wtPath, branch string
		for _, field := range bytes.Split(rec, []byte{0}) {
			if p, ok := strings.CutPrefix(string(field), "worktree "); ok {
				wtPath = p
			} else if b, ok := strings.CutPrefix(string(field), "branch "); ok {
				branch = strings.TrimPrefix(b, "refs/heads/")
			}
		}
		if wtPath == "" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(wtPath)
		rel, ok := containedRel(canonicalRoot, resolved)
		if err != nil || !ok {
			continue
		}
		ticketID := ""
		if filepath.Dir(resolved) == repoWorktreesDir && ticketIDPattern.MatchString(filepath.Base(resolved)) {
			ticketID = filepath.Base(resolved)
		}
		result = append(result, WorktreeInfo{Path: resolved, RelPath: filepath.ToSlash(rel), Branch: branch, TicketID: ticketID})
	}
	return result
}

func execGit(ctx context.Context, canonicalRoot, repoPath string, args ...string) ([]byte, error) {
	pathVal := os.Getenv("PATH")
	if pathVal == "" {
		pathVal = "/usr/bin:/bin"
	}
	env := []string{"PATH=" + pathVal, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS="}
	if ceiling := filepath.Dir(canonicalRoot); ceiling != "" && ceiling != canonicalRoot {
		env = append(env, "GIT_CEILING_DIRECTORIES="+ceiling)
	}
	for _, k := range []string{"TMPDIR", "LANG", "LC_ALL"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	cmd := exec.CommandContext(ctx, "git", append(append([]string{"-C", repoPath}, staticGitFlags...), args...)...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}
