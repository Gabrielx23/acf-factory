package gitbroker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func verifyAndHardenRepo(ctx context.Context, gitBin, clientRoot, mount, repoDir string, extraTargets, relArgs []string) ([]string, []string, error) {
	visited := map[string]uint8{}
	flags, baseDirs, err := verifyRepo(ctx, gitBin, clientRoot, mount, repoDir, visited, true)
	if err != nil {
		return nil, nil, err
	}
	for _, rel := range relArgs {
		isPath := strings.HasPrefix(rel, "/")
		for _, base := range baseDirs {
			if base == repoDir {
				continue
			}
			tgts, _, err := verifyLocalRemoteCandidates(clientRoot, mount, base, rel, isPath)
			if err != nil {
				return nil, nil, err
			}
			extraTargets = append(extraTargets, tgts...)
		}
	}
	for _, tgt := range extraTargets {
		if _, _, err := verifyRepo(ctx, gitBin, clientRoot, mount, tgt, visited, false); err != nil {
			return nil, nil, err
		}
	}
	return flags, baseDirs, nil
}

const (
	visitSource uint8 = 1
	visitTarget uint8 = 2
)

func verifyRepo(ctx context.Context, gitBin, clientRoot, mount, repoDir string, visited map[string]uint8, collectFlags bool) ([]string, []string, error) {
	mask := visitTarget
	if collectFlags {
		mask = visitSource
	}
	if visited[repoDir]&mask != 0 {
		return nil, nil, nil
	}
	visited[repoDir] |= mask
	gitOut := func(args ...string) ([]byte, error) {
		c := exec.CommandContext(ctx, gitBin, append(append([]string{"-c", "core.sshCommand=false"}, staticSafeFlags...), args...)...)
		c.Env = sanitizedEnv("git", clientRoot, "", "")
		return c.Output()
	}
	out, err := gitOut("-C", repoDir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--is-inside-work-tree")
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err != nil || len(lines) != 3 {
		return nil, nil, fmt.Errorf("%w: invalid git repo", ErrForbidden)
	}
	gitDir, commonDir, inWorkTree := lines[0], lines[1], lines[2]
	for _, d := range []string{gitDir, commonDir} {
		if _, err := mapAndVerifyPath(clientRoot, "", "", d, false); err != nil {
			return nil, nil, err
		}
	}
	baseDirs := []string{repoDir}
	addBase := func(d string) {
		if d != "" && !slices.Contains(baseDirs, d) {
			baseDirs = append(baseDirs, d)
		}
	}
	if inWorkTree == "true" {
		if topOut, topErr := gitOut("-C", repoDir, "rev-parse", "--path-format=absolute", "--show-toplevel"); topErr != nil {
			return nil, nil, fmt.Errorf("%w: invalid git worktree", ErrForbidden)
		} else if topLevel, err := mapAndVerifyPath(clientRoot, "", "", strings.TrimSpace(string(topOut)), true); err != nil {
			return nil, nil, err
		} else {
			addBase(topLevel)
		}
	}
	addBase(filepath.Clean(gitDir))
	visited[gitDir] |= mask
	dirs := []string{commonDir}
	if gitDir != commonDir {
		dirs = append(dirs, gitDir)
	}
	for _, dir := range dirs {
		for _, sub := range []string{"remotes", "branches"} {
			p := filepath.Join(dir, sub)
			fi, err := os.Lstat(p)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
				return nil, nil, fmt.Errorf("%w: forbidden legacy %s dir", ErrForbidden, sub)
			}
			if entries, rerr := os.ReadDir(p); rerr != nil || len(entries) > 0 {
				return nil, nil, fmt.Errorf("%w: forbidden legacy %s dir", ErrForbidden, sub)
			}
		}
		if err := rejectSymlinksInTree(dir); err != nil {
			return nil, nil, err
		}
		if err := verifyAlternates(clientRoot, filepath.Join(dir, "objects"), 0, map[string]bool{}); err != nil {
			return nil, nil, err
		}
		if !collectFlags {
			hooksDir := filepath.Join(dir, "hooks")
			if hfi, herr := os.Lstat(hooksDir); herr == nil {
				if hfi.Mode()&os.ModeSymlink != 0 || !hfi.IsDir() {
					return nil, nil, fmt.Errorf("%w: forbidden hooks dir in target repo", ErrForbidden)
				}
				entries, rerr := os.ReadDir(hooksDir)
				if rerr != nil {
					return nil, nil, fmt.Errorf("%w: inspect hooks dir: %v", ErrForbidden, rerr)
				}
				for _, e := range entries {
					if !strings.HasSuffix(e.Name(), ".sample") {
						return nil, nil, fmt.Errorf("%w: forbidden hook %q in target repo", ErrForbidden, e.Name())
					}
				}
			} else if !errors.Is(herr, os.ErrNotExist) {
				return nil, nil, fmt.Errorf("%w: stat hooks dir: %v", ErrForbidden, herr)
			}
		}
	}
	var flags, cfgPaths []string
	seenRemoteURL := map[string]bool{}
	for _, dir := range dirs {
		cfgPaths = append(cfgPaths, filepath.Join(dir, "config"), filepath.Join(dir, "config.worktree"))
	}
	for _, cfgPath := range cfgPaths {
		resCfg, ok, err := verifyExistingPath(clientRoot, cfgPath)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		if out, err = gitOut("config", "--file", resCfg, "--list", "-z"); err != nil {
			return nil, nil, fmt.Errorf("%w: inspect git config: %v", ErrForbidden, err)
		}
		for _, rec := range strings.Split(string(out), "\x00") {
			if rec == "" {
				continue
			}
			key, val, _ := strings.Cut(rec, "\n")
			lowKey := strings.ToLower(key)
			if strings.ContainsRune(key, '=') || slices.Contains(forbiddenCfgKeys, lowKey) || slices.ContainsFunc(forbiddenCfgPrefixes, func(p string) bool { return strings.HasPrefix(lowKey, p) }) ||
				(strings.HasPrefix(lowKey, "remote.") && (strings.HasSuffix(lowKey, ".uploadpack") || strings.HasSuffix(lowKey, ".receivepack") || strings.HasSuffix(lowKey, ".vcs") || strings.HasSuffix(lowKey, ".pushurl"))) ||
				(strings.HasPrefix(lowKey, "branch.") && strings.HasSuffix(lowKey, ".mergeoptions")) ||
				(strings.HasPrefix(lowKey, "filter.") && !strings.HasSuffix(lowKey, ".clean") && !strings.HasSuffix(lowKey, ".smudge") && !strings.HasSuffix(lowKey, ".process") && !strings.HasSuffix(lowKey, ".required")) ||
				(!collectFlags && (lowKey == "core.hookspath" || lowKey == "core.fsmonitor" || lowKey == "core.sshcommand" || strings.HasPrefix(lowKey, "receive.") || strings.HasPrefix(lowKey, "filter."))) {
				return nil, nil, fmt.Errorf("%w: forbidden git config %q", ErrForbidden, key)
			}
			switch {
			case strings.HasPrefix(lowKey, "branch.") && (strings.HasSuffix(lowKey, ".remote") || strings.HasSuffix(lowKey, ".pushremote")):
				for _, base := range baseDirs {
					if err := validateBranchRemote(base, val); err != nil {
						return nil, nil, err
					}
				}
			case strings.HasPrefix(lowKey, "remote.") && strings.HasSuffix(lowKey, ".url"):
				if seenRemoteURL[lowKey] {
					return nil, nil, fmt.Errorf("%w: duplicate git config %q", ErrForbidden, key)
				}
				seenRemoteURL[lowKey] = true
				for _, base := range baseDirs {
					tgts, err := validateRemoteSpec(clientRoot, "", base, strings.TrimSpace(val))
					if err != nil {
						return nil, nil, err
					}
					for _, tgt := range tgts {
						if _, _, err := verifyRepo(ctx, gitBin, clientRoot, mount, tgt, visited, false); err != nil {
							return nil, nil, err
						}
					}
				}
			case collectFlags && (strings.HasPrefix(lowKey, "filter.") || (strings.HasPrefix(lowKey, "merge.") && strings.HasSuffix(lowKey, ".driver")) || (strings.HasPrefix(lowKey, "diff.") && (strings.HasSuffix(lowKey, ".textconv") || strings.HasSuffix(lowKey, ".command")))):
				flags = append(flags, "-c", key+map[bool]string{true: "=false", false: "="}[strings.HasSuffix(lowKey, ".required")])
			}
		}
	}
	return flags, baseDirs, nil
}

func rejectSymlinksInTree(root string) error {
	fi, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("%w: stat %s: %v", ErrForbidden, filepath.Base(root), err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: symlink not allowed: %s", ErrForbidden, filepath.Base(root))
	}
	return filepath.WalkDir(root, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return fmt.Errorf("%w: walk %s: %v", ErrForbidden, filepath.Base(p), werr)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink not allowed: %s", ErrForbidden, filepath.Base(p))
		}
		return nil
	})
}

func validateBranchRemote(repoDir, raw string) error {
	v := strings.TrimSpace(raw)
	if v == "." {
		return nil
	}
	if !plainRemoteRe.MatchString(v) || strings.Contains(v, "..") {
		return fmt.Errorf("%w: forbidden branch remote %q", ErrForbidden, raw)
	}
	for _, cand := range []string{v, v + ".git", filepath.Join(v, ".git")} {
		if _, err := os.Lstat(filepath.Join(repoDir, cand)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: branch remote %q resolves to local path", ErrForbidden, raw)
		}
	}
	return nil
}

func verifyAlternates(clientRoot, objDir string, depth int, visited map[string]bool) error {
	if depth > 5 {
		return fmt.Errorf("%w: alternates depth exceeded", ErrForbidden)
	}
	fi, err := os.Lstat(objDir)
	if err != nil {
		if depth == 0 && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%w: stat objects: %v", ErrForbidden, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: symlinked objects dir not allowed", ErrForbidden)
	}
	resObjDir, err := mapAndVerifyPath(clientRoot, "", "", objDir, true)
	if err != nil {
		return err
	}
	if visited[resObjDir] {
		return nil
	}
	visited[resObjDir] = true
	if depth > 0 {
		if err := rejectSymlinksInTree(resObjDir); err != nil {
			return err
		}
	}
	resAlt, ok, err := verifyExistingPath(clientRoot, filepath.Join(resObjDir, "info", "alternates"))
	if err != nil || !ok {
		return err
	}
	data, err := os.ReadFile(resAlt)
	if err != nil {
		return fmt.Errorf("%w: read alternates: %v", ErrForbidden, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			if strings.ContainsAny(line, "\"\\") || hasDotDotSegment(line) {
				return fmt.Errorf("%w: invalid alternates line %q", ErrForbidden, line)
			}
			if err := verifyAlternates(clientRoot, resolveHostCandUncleaned(clientRoot, "", resObjDir, line), depth+1, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

func verifyExistingPath(clientRoot, p string) (string, bool, error) {
	if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	} else if err != nil {
		return "", false, fmt.Errorf("%w: stat %s: %v", ErrForbidden, filepath.Base(p), err)
	}
	res, err := mapAndVerifyPath(clientRoot, "", "", p, false)
	return res, err == nil, err
}

func validateRemoteSpec(clientRoot, mount, repoDir, raw string) ([]string, error) {
	if strings.Contains(raw, "::") || strings.HasPrefix(raw, "~") || hasDotDotSegment(raw) {
		return nil, fmt.Errorf("%w: remote %q is not allowed", ErrForbidden, raw)
	}
	if strings.HasPrefix(strings.ToLower(raw), "file://") {
		rest := raw[7:]
		if len(rest) >= 10 && strings.EqualFold(rest[:10], "localhost/") {
			rest = rest[9:]
		}
		tgts, _, err := verifyLocalRemoteCandidates(clientRoot, mount, "", rest, true)
		return tgts, err
	}
	if strings.Contains(raw, "://") {
		return nil, nil
	}
	if c, s := strings.IndexByte(raw, ':'), strings.IndexByte(raw, '/'); c > 0 && (s == -1 || c < s) && !strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "./") && !strings.HasPrefix(raw, "../") {
		if _, err := os.Lstat(filepath.Join(repoDir, raw)); err != nil {
			return nil, nil
		}
	}
	tgts, _, err := verifyLocalRemoteCandidates(clientRoot, mount, repoDir, raw, true)
	return tgts, err
}

func verifyLocalRemoteCandidates(clientRoot, mount, baseDir, raw string, requireAny bool) ([]string, string, error) {
	if hasDotDotSegment(raw) {
		return nil, "", fmt.Errorf("%w: path traversal not allowed in %q", ErrForbidden, raw)
	}
	uncleanedBase := resolveHostCandUncleaned(clientRoot, mount, baseDir, raw)
	var targets []string
	var resolved string
	seen := map[string]bool{}

	var checkCand func(hostPath string, kind int) (bool, error)
	checkCand = func(hostPath string, kind int) (bool, error) {
		if seen[hostPath] {
			return false, nil
		}
		seen[hostPath] = true
		if _, lerr := os.Lstat(hostPath); lerr != nil {
			return false, nil
		}
		res, err := mapAndVerifyPath(clientRoot, "", "", hostPath, false)
		if err != nil {
			return false, err
		}
		fi, serr := os.Stat(res)
		if serr != nil {
			return false, fmt.Errorf("%w: stat %q: %v", ErrForbidden, hostPath, serr)
		}
		switch kind {
		case 0:
			if resolved == "" {
				resolved = res
			}
			if !fi.IsDir() {
				if !fi.Mode().IsRegular() {
					return false, fmt.Errorf("%w: non-regular local remote %q not allowed", ErrForbidden, hostPath)
				}
				if err := checkNotGitFile(res); err != nil {
					return false, err
				}
			} else {
				if _, herr := os.Lstat(filepath.Join(res, "HEAD")); herr == nil {
					targets = append(targets, res)
				}
				if _, err := checkCand(filepath.Join(res, ".git"), 2); err != nil {
					return false, err
				}
			}
			if _, err := checkCand(res+".git", 1); err != nil {
				return false, err
			}
		case 1:
			if resolved == "" {
				resolved = res
			}
			if !fi.IsDir() {
				if !fi.Mode().IsRegular() {
					return false, fmt.Errorf("%w: non-regular local remote %q not allowed", ErrForbidden, hostPath)
				}
				if err := checkNotGitFile(res); err != nil {
					return false, err
				}
			} else {
				targets = append(targets, res)
			}
		case 2:
			if fi.IsDir() {
				targets = append(targets, res)
			} else if !fi.Mode().IsRegular() {
				return false, fmt.Errorf("%w: non-regular local remote %q not allowed", ErrForbidden, hostPath)
			} else if lfi, lerr := os.Lstat(hostPath); lerr != nil || lfi.Mode()&os.ModeSymlink != 0 {
				return false, fmt.Errorf("%w: symlinked gitfile %q not allowed", ErrForbidden, hostPath)
			} else {
				targets = append(targets, filepath.Dir(hostPath))
			}
		}
		return true, nil
	}

	found := false
	type candSpec struct {
		p    string
		kind int
	}
	trimmed := strings.TrimRight(uncleanedBase, "/")
	cands := []candSpec{{uncleanedBase, 0}}
	if trimmed != "" {
		cands = append(cands, candSpec{trimmed + ".git", 1})
	}
	cands = append(cands, candSpec{trimmed + "/.git", 2})
	for _, cand := range cands {
		ok, err := checkCand(cand.p, cand.kind)
		if err != nil {
			return nil, "", err
		}
		if ok {
			found = true
		}
	}
	if requireAny && !found {
		if _, err := mapAndVerifyPath(clientRoot, "", "", uncleanedBase, false); err != nil {
			return nil, "", err
		}
	}
	return targets, resolved, nil
}

func checkNotGitFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%w: open %q: %v", ErrForbidden, path, err)
	}
	defer f.Close()
	var buf [7]byte
	n, err := io.ReadFull(f, buf[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: read %q: %v", ErrForbidden, path, err)
	}
	if strings.EqualFold(string(buf[:n]), "gitdir:") {
		return fmt.Errorf("%w: gitfile local remote %q not allowed", ErrForbidden, path)
	}
	return nil
}

func resolveHostCandUncleaned(clientRoot, mount, baseDir, raw string) string {
	if m := filepath.Clean(mount); mount != "" && (raw == m || strings.HasPrefix(raw, m+"/")) {
		rest := strings.TrimPrefix(raw, m)
		if rest == "" {
			return clientRoot
		}
		return strings.TrimRight(clientRoot, "/") + rest
	}
	if baseDir != "" && !filepath.IsAbs(raw) {
		return strings.TrimRight(baseDir, "/") + "/" + raw
	}
	return raw
}

func hasDotDotSegment(p string) bool {
	for _, s := range []string{p, filepath.Clean(p)} {
		if slices.Contains(strings.Split(filepath.ToSlash(s), "/"), "..") {
			return true
		}
	}
	return false
}

func mapAndVerifyPath(clientRoot, mount, baseDir, raw string, requireDir bool) (string, error) {
	if hasDotDotSegment(raw) {
		return "", fmt.Errorf("%w: path traversal not allowed in %q", ErrForbidden, raw)
	}
	raw = resolveHostCandUncleaned(clientRoot, mount, baseDir, raw)
	resolved, err := filepath.EvalSymlinks(raw)
	if !filepath.IsAbs(raw) || err != nil {
		return "", fmt.Errorf("%w: invalid path %q", ErrForbidden, raw)
	}
	if rel, err := filepath.Rel(clientRoot, resolved); err != nil || (rel != "." && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel))) {
		return "", fmt.Errorf("%w: path escapes client root", ErrForbidden)
	}
	if fi, err := os.Stat(resolved); requireDir && (err != nil || !fi.IsDir()) {
		return "", fmt.Errorf("%w: not an accessible directory", ErrForbidden)
	}
	return resolved, nil
}
