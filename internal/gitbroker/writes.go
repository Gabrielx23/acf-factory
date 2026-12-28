package gitbroker

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	ticketBranchRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
	ghCreateValFlags   = []string{"--title", "-t", "--body", "-b", "--base", "-B", "--head", "-H", "--label", "-l", "--reviewer", "-r", "--assignee", "-a", "--repo", "-R"}
	ghCreateBoolFlags  = []string{"--draft", "-d", "--fill", "-f", "--fill-first", "--no-maintainer-edit"}
	ghCommentValFlags  = []string{"--body", "-b", "--repo", "-R"}
	ghCommentBoolFlags = []string{"--edit-last", "--create-if-none"}
)

const (
	emptyTreeOID        = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	hardenedReceivePack = "git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.sshCommand=false -c gc.auto=0 -c maintenance.auto=false -c receive.denyCurrentBranch=refuse receive-pack"
)

type DiffSummary struct{ Files, Insertions, Deletions int }
type WriteRequest struct {
	ID               string    `json:"id"`
	SessionID        string    `json:"session_id"`
	ClientID         string    `json:"client_id"`
	Tool             string    `json:"tool"`
	Args             []string  `json:"args"`
	Command          string    `json:"command"`
	TargetBranch     string    `json:"target_branch"`
	Files            int       `json:"files"`
	Insertions       int       `json:"insertions"`
	Deletions        int       `json:"deletions"`
	PipelinePassed   bool      `json:"pipeline_passed,omitempty"`
	ReviewVerdict    string    `json:"review_verdict,omitempty"`
	ReviewFamilyMode string    `json:"review_family_mode,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}
type pendingWrite struct {
	req                                  WriteRequest
	session                              *sessionState
	repoDir, remote, remoteURL, localOID string
	localPush                            bool
	validated, local, relArgs            []string
	ch                                   chan writeOutcome
}
type writeOutcome struct {
	status int
	resp   Response
}

func isWriteRequest(tool string, args []string) bool {
	if tool == "gh" {
		return len(args) >= 2 && args[0] == "pr" && (args[1] == "create" || args[1] == "comment" || args[1] == "merge")
	}
	if tool != "git" {
		return false
	}
	for i := 0; i < len(args); i++ {
		if dir, ok := strings.CutPrefix(args[i], "-C"); ok {
			if dir == "" {
				i++
			}
		} else if !slices.Contains(safeGitBoolFlags, args[i]) {
			return !strings.HasPrefix(args[i], "-") && args[i] == "push"
		}
	}
	return false
}

func isValidTicketBranch(branch string) bool {
	if !ticketBranchRe.MatchString(branch) || strings.Contains(branch, "..") || strings.Contains(branch, "//") || strings.Contains(branch, "@{") ||
		strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") || strings.HasSuffix(branch, ".lock") {
		return false
	}
	low := strings.ToLower(branch)
	return low != "main" && low != "master" && low != "head" && !strings.HasPrefix(low, "refs/")
}

func (b *Broker) runLocalGitOut(ctx context.Context, clientRoot, repoDir string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, b.gitBin, append(append([]string{"-c", "core.sshCommand=false"}, staticSafeFlags...), args...)...)
	c.Dir, c.Env = repoDir, sanitizedEnv("git", clientRoot, "", "")
	out, err := c.Output()
	return strings.TrimSpace(string(out)), err
}

func (b *Broker) handleWrite(st *sessionState, w http.ResponseWriter, r *http.Request, req Request) {
	ctx, cancel := context.WithTimeout(r.Context(), b.execTimeout)
	defer cancel()

	var (
		repoDir, remote, remoteURL, localOID, targetBranch string
		localPush                                          bool
		gateStatus                                         PushGateStatus
		validated, local, relArgs, extra                   []string
		diff                                               DiffSummary
		err                                                error
	)
	if strings.ContainsRune(req.Cwd, 0) || strings.TrimSpace(req.Cwd) == "" || slices.ContainsFunc(req.Args, func(s string) bool { return strings.ContainsRune(s, 0) }) {
		err = fmt.Errorf("%w: invalid cwd or null byte in args", ErrBadRequest)
	} else if repoDir, err = mapAndVerifyPath(st.spec.ClientRoot, st.spec.ContainerWorkDir, "", req.Cwd, true); err == nil {
		if req.Tool == "git" {
			repoDir, validated, local, relArgs, remote, remoteURL, localOID, localPush, extra, diff, err = b.validateGitPush(ctx, st.spec, req.Args, repoDir)
			targetBranch = st.spec.TicketBranch
			if err == nil {
				gateStatus, err = b.enforcePushGate(ctx, st.spec, repoDir, localOID, true)
			}
		} else if req.Tool == "gh" && st.spec.GHConfigDir != "" {
			var ghBase string
			if ghBase, err = validateGHWrite(req.Args); err == nil {
				validated, targetBranch = slices.Clone(req.Args), cmp.Or(ghBase, st.spec.TicketBranch)
				if extra, _, err = verifyAndHardenRepo(ctx, b.gitBin, st.spec.ClientRoot, st.spec.ContainerWorkDir, repoDir, nil, nil); err == nil && st.spec.TicketBranch != "" {
					diff = b.bestEffortBranchDiff(ctx, st.spec.ClientRoot, repoDir, st.spec.TicketBranch, targetBranch)
				}
			}
		} else {
			err = fmt.Errorf("%w: unsupported tool or missing gh_config_dir", ErrForbidden)
		}
	}
	if err != nil {
		b.emitBrokerAudit(r.Context(), st, "refused", err.Error(), map[string]any{"tool": req.Tool, "args": req.Args})
		writeJSON(w, map[bool]int{true: http.StatusBadRequest, false: http.StatusForbidden}[errors.Is(err, ErrBadRequest)], Response{ExitCode: 1, Error: err.Error()})
		return
	}
	if req.Tool == "git" && st.spec.AutoApproveTicketPush {
		// Re-verify repo/remote/branch state after PrePushPipeline (which runs inside the writable container)
		// to close any TOCTOU window before executing host git push.
		freshRemote, freshLocal, freshRel, rErr := validateGitRemoteArg(remote, repoDir, st.spec.ClientRoot, st.spec.ContainerWorkDir)
		var freshBase []string
		if rErr == nil && (freshRemote != remote || !slices.Equal(freshLocal, local)) {
			rErr = fmt.Errorf("%w: remote target changed during pre-push check", ErrForbidden)
		}
		if rErr == nil {
			extra, freshBase, rErr = verifyAndHardenRepo(ctx, b.gitBin, st.spec.ClientRoot, st.spec.ContainerWorkDir, repoDir, freshLocal, freshRel)
		}
		if rErr == nil {
			if curURL := b.resolveRemoteURL(ctx, st.spec.ClientRoot, repoDir, remote); curURL != remoteURL {
				rErr = fmt.Errorf("%w: remote URL changed during pre-push check", ErrForbidden)
			} else if curLocal, lErr := b.isLocalPushTarget(ctx, st.spec.ClientRoot, repoDir, remote, freshLocal, freshRel, freshBase); lErr != nil {
				rErr = lErr
			} else if curLocal != localPush {
				rErr = fmt.Errorf("%w: remote locality changed during pre-push check", ErrForbidden)
			} else if curOID, _, vErr := b.verifyFastForwardPush(ctx, st.spec, repoDir, extra, remote, targetBranch); vErr != nil {
				rErr = vErr
			} else if curOID != localOID {
				rErr = fmt.Errorf("%w: ticket branch changed during pre-push check", ErrForbidden)
			}
		}
		if rErr != nil {
			b.emitBrokerAudit(r.Context(), st, "refused", rErr.Error(), map[string]any{"tool": req.Tool, "target_branch": targetBranch})
			writeJSON(w, http.StatusForbidden, Response{ExitCode: 1, Error: rErr.Error()})
			return
		}
		resp := b.execTool(ctx, st.spec, repoDir, req.Tool, extra, buildGitPushArgs(remote, localOID, targetBranch, localPush))
		b.emitBrokerAudit(r.Context(), st, "auto-approved", req.Tool+" "+strings.Join(validated, " "), map[string]any{"tool": req.Tool, "target_branch": targetBranch, "exit_code": resp.ExitCode})
		writeJSON(w, http.StatusOK, resp)
		return
	}

	var rawID [16]byte
	_, _ = rand.Read(rawID[:])
	id := fmt.Sprintf("%x", rawID)
	wr := WriteRequest{
		ID: id, SessionID: st.spec.SessionID, ClientID: st.spec.ClientID, Tool: req.Tool, Args: slices.Clone(req.Args),
		Command: req.Tool + " " + strings.Join(validated, " "), TargetBranch: targetBranch,
		Files: diff.Files, Insertions: diff.Insertions, Deletions: diff.Deletions,
		PipelinePassed: gateStatus.PipelinePassed, ReviewVerdict: gateStatus.ReviewVerdict, ReviewFamilyMode: gateStatus.ReviewFamilyMode,
		CreatedAt: time.Now().UTC(),
	}
	pw := &pendingWrite{req: wr, session: st, repoDir: repoDir, remote: remote, remoteURL: remoteURL, localOID: localOID, localPush: localPush, validated: validated, local: local, relArgs: relArgs, ch: make(chan writeOutcome, 1)}
	b.mu.Lock()
	if _, ok := b.sessions[st.spec.SessionID]; !ok {
		b.mu.Unlock()
		writeJSON(w, http.StatusServiceUnavailable, Response{ExitCode: 1, Error: ErrSessionNotFound.Error()})
		return
	}
	b.pending[id] = pw
	b.mu.Unlock()
	b.emitBrokerAudit(r.Context(), st, "queued", wr.Command, map[string]any{"write_id": id, "tool": req.Tool, "target_branch": targetBranch, "files": diff.Files})

	select {
	case out := <-pw.ch:
		writeJSON(w, out.status, out.resp)
	case <-r.Context().Done():
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
	}
}

func (b *Broker) enforcePushGate(ctx context.Context, spec SessionSpec, repoDir, commitOID string, allowPrePush bool) (PushGateStatus, error) {
	if b.pushGate == nil {
		return PushGateStatus{}, nil
	}
	status, err := b.pushGate.CheckCommitGate(ctx, spec.ClientID, repoDir, commitOID, spec.RequireBlindReview)
	if err != nil {
		return status, fmt.Errorf("%w: push gate check failed: %v", ErrForbidden, err)
	}
	if !status.PipelinePassed && allowPrePush && b.prePushPipeline != nil {
		if pErr := b.prePushPipeline(ctx, spec, repoDir, commitOID); pErr != nil {
			return status, fmt.Errorf("%w: pre-push local pipeline failed: %v", ErrForbidden, pErr)
		}
		status, err = b.pushGate.CheckCommitGate(ctx, spec.ClientID, repoDir, commitOID, spec.RequireBlindReview)
		if err != nil {
			return status, fmt.Errorf("%w: push gate re-check failed: %v", ErrForbidden, err)
		}
	}
	if !status.PipelinePassed {
		return status, fmt.Errorf("%w: push blocked — green local pipeline required for %s (%s)", ErrForbidden, shortOID(commitOID), cmp.Or(status.Reason, "pipeline not passed"))
	}
	if spec.RequireBlindReview && !status.ReviewApproved {
		return status, fmt.Errorf("%w: push blocked — blind review APPROVE required for %s (verdict: %s)", ErrForbidden, shortOID(commitOID), cmp.Or(status.ReviewVerdict, "missing"))
	}
	return status, nil
}

func shortOID(oid string) string {
	if len(oid) > 12 {
		return oid[:12]
	}
	return oid
}

func buildGitPushArgs(remote, localOID, branch string, localPush bool) []string {
	args := []string{"push"}
	if localPush {
		args = append(args, "--receive-pack="+hardenedReceivePack)
	}
	return append(args, "--", remote, localOID+":refs/heads/"+branch)
}

func (b *Broker) resolveRemoteURL(ctx context.Context, clientRoot, repoDir, remote string) string {
	if !strings.HasPrefix(remote, "/") {
		if out, err := b.runLocalGitOut(ctx, clientRoot, repoDir, "config", "--get-all", "--", "remote."+remote+".url"); err == nil && strings.TrimSpace(out) != "" {
			return "config:" + out
		}
	}
	return "literal:" + remote
}

func (b *Broker) isLocalPushTarget(ctx context.Context, clientRoot, repoDir, remote string, localTargets, relArgs, baseDirs []string) (bool, error) {
	if !strings.HasPrefix(remote, "/") {
		out, err := b.runLocalGitOut(ctx, clientRoot, repoDir, "config", "--get-all", "--", "remote."+remote+".url")
		if err == nil && strings.TrimSpace(out) != "" {
			bases := baseDirs
			if len(bases) == 0 {
				bases = []string{repoDir}
			}
			for _, line := range strings.Split(out, "\n") {
				if u := strings.TrimSpace(line); u != "" {
					if strings.HasPrefix(strings.ToLower(u), "file://") {
						return true, nil
					}
					for _, base := range bases {
						tgts, err := validateRemoteSpec(clientRoot, "", base, u)
						if err != nil {
							return false, err
						}
						if len(tgts) > 0 {
							return true, nil
						}
					}
				}
			}
			return false, nil
		}
	}
	if strings.HasPrefix(strings.ToLower(remote), "file://") {
		return true, nil
	}
	if strings.Contains(remote, "://") {
		return false, nil
	}
	isPathPrefix := strings.HasPrefix(remote, "/") || strings.HasPrefix(remote, "./") || strings.HasPrefix(remote, "../")
	if c, s := strings.IndexByte(remote, ':'), strings.IndexByte(remote, '/'); c > 0 && (s == -1 || c < s) && !isPathPrefix {
		return false, nil
	}
	if len(localTargets) > 0 {
		return true, nil
	}
	for _, rel := range relArgs {
		isPath := strings.HasPrefix(rel, "/")
		for _, base := range baseDirs {
			if base == repoDir {
				continue
			}
			tgts, _, err := verifyLocalRemoteCandidates(clientRoot, "", base, rel, isPath)
			if err != nil {
				return false, err
			}
			if len(tgts) > 0 {
				return true, nil
			}
		}
	}
	return false, nil
}

func (b *Broker) validateGitPush(ctx context.Context, spec SessionSpec, args []string, curDir string) (_ string, _ []string, _ []string, _ []string, _ string, _ string, _ string, _ bool, _ []string, _ DiffSummary, err error) {
	i, curDir, err := parseGitGlobalFlags(args, curDir, spec.ClientRoot, spec.ContainerWorkDir)
	if err != nil {
		return "", nil, nil, nil, "", "", "", false, nil, DiffSummary{}, err
	}
	if i >= len(args) || args[i] != "push" {
		return "", nil, nil, nil, "", "", "", false, nil, DiffSummary{}, fmt.Errorf("%w: git subcommand is not allowed", ErrForbidden)
	}
	sub := slices.Clone(args[i:])
	if len(sub) != 3 {
		return "", nil, nil, nil, "", "", "", false, nil, DiffSummary{}, fmt.Errorf("%w: git push requires exactly <remote> <ticket-branch>", ErrForbidden)
	}
	remote, branch := sub[1], sub[2]
	if remote == "" || strings.HasPrefix(remote, "-") || branch == "" || strings.HasPrefix(branch, "-") {
		return "", nil, nil, nil, "", "", "", false, nil, DiffSummary{}, fmt.Errorf("%w: git push flags and empty args are forbidden", ErrForbidden)
	}
	if !isValidTicketBranch(spec.TicketBranch) || branch != spec.TicketBranch {
		return "", nil, nil, nil, "", "", "", false, nil, DiffSummary{}, fmt.Errorf("%w: push allowed only to assigned ticket branch", ErrForbidden)
	}
	newRemote, local, relArgs, err := validateGitRemoteArg(remote, curDir, spec.ClientRoot, spec.ContainerWorkDir)
	if err != nil {
		return "", nil, nil, nil, "", "", "", false, nil, DiffSummary{}, err
	}
	sub[1] = newRemote
	extra, baseDirs, err := verifyAndHardenRepo(ctx, b.gitBin, spec.ClientRoot, spec.ContainerWorkDir, curDir, local, relArgs)
	if err != nil {
		return "", nil, nil, nil, "", "", "", false, nil, DiffSummary{}, err
	}
	remoteURL := b.resolveRemoteURL(ctx, spec.ClientRoot, curDir, newRemote)
	localPush, err := b.isLocalPushTarget(ctx, spec.ClientRoot, curDir, newRemote, local, relArgs, baseDirs)
	if err != nil {
		return "", nil, nil, nil, "", "", "", false, nil, DiffSummary{}, err
	}
	localOID, remoteOID, err := b.verifyFastForwardPush(ctx, spec, curDir, extra, newRemote, branch)
	if err != nil {
		return "", nil, nil, nil, "", "", "", false, nil, DiffSummary{}, err
	}
	return curDir, sub, local, relArgs, newRemote, remoteURL, localOID, localPush, extra, b.computeDiffSummary(ctx, spec.ClientRoot, curDir, remoteOID, localOID), nil
}

func (b *Broker) verifyFastForwardPush(ctx context.Context, spec SessionSpec, repoDir string, extra []string, remote, branch string) (string, string, error) {
	localOID, err := b.runLocalGitOut(ctx, spec.ClientRoot, repoDir, "rev-parse", "--verify", "--end-of-options", "refs/heads/"+branch+"^{commit}")
	if err != nil || localOID == "" {
		return "", "", fmt.Errorf("%w: ticket branch %q not found locally", ErrForbidden, branch)
	}
	lsResp := b.execTool(ctx, spec, repoDir, "git", extra, []string{"ls-remote", "--heads", "--", remote, "refs/heads/" + branch})
	if lsResp.ExitCode != 0 || lsResp.Error != "" {
		return "", "", fmt.Errorf("%w: failed to inspect remote ref", ErrForbidden)
	}
	var remoteOID string
	for _, line := range strings.Split(strings.TrimSpace(lsResp.Stdout), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "refs/heads/"+branch {
			remoteOID = f[0]
			break
		}
	}
	if remoteOID != "" {
		if _, err := b.runLocalGitOut(ctx, spec.ClientRoot, repoDir, "merge-base", "--is-ancestor", remoteOID, localOID); err != nil {
			return "", "", fmt.Errorf("%w: non-fast-forward push rejected", ErrForbidden)
		}
	}
	return localOID, remoteOID, nil
}

func (b *Broker) computeDiffSummary(ctx context.Context, clientRoot, repoDir, baseOID, headOID string) DiffSummary {
	out, err := b.runLocalGitOut(ctx, clientRoot, repoDir, "diff", "--numstat", cmp.Or(baseOID, emptyTreeOID), headOID)
	if err != nil {
		return DiffSummary{}
	}
	var sum DiffSummary
	for _, line := range strings.Split(out, "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) < 3 {
			continue
		}
		sum.Files++
		if n, err := strconv.Atoi(parts[0]); err == nil {
			sum.Insertions += n
		}
		if n, err := strconv.Atoi(parts[1]); err == nil {
			sum.Deletions += n
		}
	}
	return sum
}

func (b *Broker) bestEffortBranchDiff(ctx context.Context, clientRoot, repoDir, headBranch, baseBranch string) DiffSummary {
	headOID, err := b.runLocalGitOut(ctx, clientRoot, repoDir, "rev-parse", "--verify", "--end-of-options", "refs/heads/"+headBranch+"^{commit}")
	if err != nil || headOID == "" {
		return DiffSummary{}
	}
	baseOID := ""
	for _, cand := range []string{baseBranch, "origin/main", "main", "origin/master", "master"} {
		if cand != "" && cand != headBranch {
			if candOID, err := b.runLocalGitOut(ctx, clientRoot, repoDir, "rev-parse", "--verify", "--end-of-options", cand+"^{commit}"); err == nil && candOID != "" {
				if mb, err := b.runLocalGitOut(ctx, clientRoot, repoDir, "merge-base", candOID, headOID); err == nil && mb != "" {
					baseOID = mb
					break
				}
			}
		}
	}
	return b.computeDiffSummary(ctx, clientRoot, repoDir, baseOID, headOID)
}
func validateGHWrite(args []string) (string, error) {
	if len(args) < 2 || args[0] != "pr" || (args[1] != "create" && args[1] != "comment") {
		return "", fmt.Errorf("%w: gh subcommand is not allowed", ErrForbidden)
	}
	valFlags, boolFlags, maxPos := ghCreateValFlags, ghCreateBoolFlags, 0
	if args[1] == "comment" {
		valFlags, boolFlags, maxPos = ghCommentValFlags, ghCommentBoolFlags, 1
	}
	var baseBranch string
	posArgs, afterDashDash := 0, false
	for i := 2; i < len(args); i++ {
		a := args[i]
		if !afterDashDash && a == "--" {
			afterDashDash = true
		} else if !afterDashDash && strings.HasPrefix(a, "-") {
			flag, val, hasEq := strings.Cut(a, "=")
			if slices.Contains(boolFlags, flag) && !hasEq {
				continue
			}
			if !slices.Contains(valFlags, flag) {
				return "", fmt.Errorf("%w: gh flag %q is not allowed", ErrForbidden, a)
			}
			if !hasEq {
				if i++; i >= len(args) {
					return "", fmt.Errorf("%w: missing value for %s", ErrBadRequest, flag)
				}
				val = args[i]
			}
			if flag == "--base" || flag == "-B" {
				if val == "" || strings.HasPrefix(val, "-") {
					return "", fmt.Errorf("%w: invalid --base branch %q", ErrForbidden, val)
				}
				baseBranch = val
			}
		} else if posArgs++; posArgs > maxPos {
			return "", fmt.Errorf("%w: unexpected positional argument %q", ErrForbidden, a)
		}
	}
	return baseBranch, nil
}
func (b *Broker) PendingRequests() []WriteRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]WriteRequest, 0, len(b.pending))
	for _, pw := range b.pending {
		out = append(out, pw.req)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}
func (b *Broker) Approve(ctx context.Context, id string) (Response, error) {
	b.mu.Lock()
	pw, ok := b.pending[id]
	var sessOK bool
	if ok {
		delete(b.pending, id)
		_, sessOK = b.sessions[pw.session.spec.SessionID]
	}
	b.mu.Unlock()
	if !ok {
		return Response{}, fmt.Errorf("%w: %s", ErrWriteNotFound, id)
	}
	if !sessOK {
		err := fmt.Errorf("%w: %s", ErrSessionNotFound, pw.session.spec.SessionID)
		pw.ch <- writeOutcome{status: http.StatusForbidden, resp: Response{ExitCode: 1, Error: err.Error()}}
		return Response{ExitCode: 1, Error: err.Error()}, err
	}

	execCtx, cancel := context.WithTimeout(ctx, b.execTimeout)
	defer cancel()
	var extra, baseDirs []string
	var localPush bool
	var err error
	if _, err = mapAndVerifyPath(pw.session.spec.ClientRoot, "", "", pw.repoDir, true); err == nil {
		localTargets, relArgs := pw.local, pw.relArgs
		if pw.req.Tool == "git" {
			var freshRemote string
			freshRemote, localTargets, relArgs, err = validateGitRemoteArg(pw.remote, pw.repoDir, pw.session.spec.ClientRoot, pw.session.spec.ContainerWorkDir)
			if err == nil && (freshRemote != pw.remote || !slices.Equal(localTargets, pw.local)) {
				err = fmt.Errorf("%w: remote target changed while awaiting approval", ErrForbidden)
			}
		}
		if err == nil {
			if extra, baseDirs, err = verifyAndHardenRepo(execCtx, b.gitBin, pw.session.spec.ClientRoot, pw.session.spec.ContainerWorkDir, pw.repoDir, localTargets, relArgs); err == nil {
				if pw.req.Tool == "git" {
					if !isValidTicketBranch(pw.session.spec.TicketBranch) || pw.validated[2] != pw.session.spec.TicketBranch {
						err = fmt.Errorf("%w: push allowed only to assigned ticket branch", ErrForbidden)
					} else if curRemoteURL := b.resolveRemoteURL(execCtx, pw.session.spec.ClientRoot, pw.repoDir, pw.remote); curRemoteURL != pw.remoteURL {
						err = fmt.Errorf("%w: remote URL changed while awaiting approval", ErrForbidden)
					} else if localPush, err = b.isLocalPushTarget(execCtx, pw.session.spec.ClientRoot, pw.repoDir, pw.remote, localTargets, relArgs, baseDirs); err == nil {
						if localPush != pw.localPush {
							err = fmt.Errorf("%w: remote target locality changed while awaiting approval", ErrForbidden)
						} else if curOID, _, verr := b.verifyFastForwardPush(execCtx, pw.session.spec, pw.repoDir, extra, pw.remote, pw.validated[2]); verr != nil {
							err = verr
						} else if curOID != pw.localOID {
							err = fmt.Errorf("%w: ticket branch changed while awaiting approval", ErrForbidden)
						} else if _, err = b.enforcePushGate(execCtx, pw.session.spec, pw.repoDir, curOID, false); err != nil {
							// Push gate failed or commit lost approval while awaiting human click.
						}
					}
				} else if pw.session.spec.GHConfigDir == "" {
					err = fmt.Errorf("%w: missing gh_config_dir", ErrForbidden)
				} else {
					_, err = validateGHWrite(pw.req.Args)
				}
			}
		}
	}
	if err != nil {
		b.emitBrokerAudit(ctx, pw.session, "refused", err.Error(), map[string]any{"write_id": id, "tool": pw.req.Tool})
		resp := Response{ExitCode: 1, Error: err.Error()}
		pw.ch <- writeOutcome{status: http.StatusForbidden, resp: resp}
		return resp, err
	}
	execArgs := pw.validated
	if pw.req.Tool == "git" {
		execArgs = buildGitPushArgs(pw.remote, pw.localOID, pw.validated[2], localPush)
	}
	resp := b.execTool(execCtx, pw.session.spec, pw.repoDir, pw.req.Tool, extra, execArgs)
	b.emitBrokerAudit(ctx, pw.session, "approved", pw.req.Command, map[string]any{"write_id": id, "tool": pw.req.Tool, "exit_code": resp.ExitCode})
	pw.ch <- writeOutcome{status: http.StatusOK, resp: resp}
	return resp, nil
}
func (b *Broker) Deny(ctx context.Context, id string) error {
	b.mu.Lock()
	pw, ok := b.pending[id]
	if ok {
		delete(b.pending, id)
	}
	b.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrWriteNotFound, id)
	}
	b.emitBrokerAudit(ctx, pw.session, "denied", pw.req.Command, map[string]any{"write_id": id, "tool": pw.req.Tool})
	pw.ch <- writeOutcome{status: http.StatusForbidden, resp: Response{ExitCode: 1, Error: "write request denied"}}
	return nil
}
func (b *Broker) cancelSessionWritesLocked(sessionID string) {
	for id, pw := range b.pending {
		if pw.session.spec.SessionID == sessionID {
			delete(b.pending, id)
			pw.ch <- writeOutcome{status: http.StatusServiceUnavailable, resp: Response{ExitCode: 1, Error: ErrSessionNotFound.Error()}}
		}
	}
}
func (b *Broker) ApprovalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/writes", func(w http.ResponseWriter, r *http.Request) {
		writeAnyJSON(w, http.StatusOK, map[string]any{"requests": b.PendingRequests()})
	})
	mux.HandleFunc("POST /v1/writes/{id}/approve", func(w http.ResponseWriter, r *http.Request) {
		resp, err := b.Approve(r.Context(), r.PathValue("id"))
		if err != nil {
			status := map[bool]int{true: http.StatusNotFound, false: map[bool]int{true: http.StatusBadRequest, false: http.StatusForbidden}[errors.Is(err, ErrBadRequest)]}[errors.Is(err, ErrWriteNotFound) || errors.Is(err, ErrSessionNotFound)]
			writeJSON(w, status, Response{ExitCode: 1, Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})
	mux.HandleFunc("POST /v1/writes/{id}/deny", func(w http.ResponseWriter, r *http.Request) {
		if err := b.Deny(r.Context(), r.PathValue("id")); err != nil {
			writeJSON(w, map[bool]int{true: http.StatusNotFound, false: http.StatusBadRequest}[errors.Is(err, ErrWriteNotFound)], Response{ExitCode: 1, Error: err.Error()})
			return
		}
		writeAnyJSON(w, http.StatusOK, map[string]string{"status": "denied"})
	})
	return mux
}
