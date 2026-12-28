package gitbroker

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
)

var (
	ErrUnauthorized, ErrForbidden, ErrBadRequest, ErrSessionExists, ErrSessionNotFound, ErrWriteNotFound = errors.New("unauthorized"), errors.New("forbidden"), errors.New("invalid request"), errors.New("session broker already active"), errors.New("session broker not found"), errors.New("write request not found")
	sessionIDRe, sshAliasRe, plainRemoteRe                                                               = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`), regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`), regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	allowedGitSubcmds, safeGitBoolFlags                                                                  = strings.Fields("fetch pull clone ls-remote"), strings.Fields("--no-pager -p --paginate --bare --no-replace-objects --literal-pathspecs --glob-pathspecs --noglob-pathspecs --icase-pathspecs")
	allowedGHSubcmds, staticSafeFlags                                                                    = []string{"pr view", "pr list", "pr checks", "pr diff", "run view", "run list", "repo view", "issue view", "issue list"}, []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.gitProxy=", "-c", "core.askPass=", "-c", "core.alternateRefsCommand=", "-c", "uploadpack.packObjectsHook=", "-c", "gpg.program=false", "-c", "gpg.ssh.program=false", "-c", "gpg.x509.program=false", "-c", "fetch.recurseSubmodules=false", "-c", "push.followTags=false", "-c", "push.recurseSubmodules=no", "-c", "push.gpgSign=false", "-c", "filter.*.clean=", "-c", "filter.*.smudge=", "-c", "diff.external=", "-c", "credential.helper=", "-c", "core.pager=cat", "-c", "core.editor=false", "-c", "sequence.editor=false", "-c", "protocol.ext.allow=never", "-c", "pull.twohead=ort", "-c", "pull.octopus=octopus"}
	forbiddenCfgPrefixes, forbiddenCfgKeys                                                               = []string{"include.", "includeif.", "url.", "credential.", "gpg.", "submodule.", "protocol.", "remotes."}, []string{"core.gitproxy", "core.askpass", "core.alternaterefscommand", "uploadpack.packobjectshook", "core.editor", "sequence.editor", "core.worktree", "pull.twohead", "pull.octopus"}
	ghGitConfigs                                                                                         = [][2]string{{"core.hooksPath", "/dev/null"}, {"core.fsmonitor", "false"}, {"core.sshCommand", "false"}, {"core.gitProxy", ""}, {"core.askPass", ""}, {"credential.helper", ""}, {"protocol.ext.allow", "never"}, {"fetch.recurseSubmodules", "false"}, {"diff.external", ""}, {"core.editor", "false"}, {"sequence.editor", "false"}, {"core.pager", "cat"}, {"push.followTags", "false"}, {"push.recurseSubmodules", "no"}, {"push.gpgSign", "false"}}
)

// PushGateStatus reports verification state for a single commit SHA.
type PushGateStatus struct {
	PipelinePassed   bool
	ReviewApproved   bool
	ReviewVerdict    string
	ReviewFamilyMode string
	Reason           string
}

// PushGateChecker verifies that a commit satisfies local pipeline and blind-review gates.
type PushGateChecker interface {
	CheckCommitGate(ctx context.Context, clientID, repoDir, commitSHA string, requireBlindReview bool) (PushGateStatus, error)
}

type Options struct {
	Audit             *audit.Store
	GitBin, GHBin     string
	ExecTimeout       time.Duration
	ComposeRunner     ComposeActionRunner
	PushGate          PushGateChecker
	PrePushPipeline   func(ctx context.Context, spec SessionSpec, repoDir, commitSHA string) error
	EnableLoopbackTCP bool
}
type SessionSpec struct {
	SessionID, ClientID, ClientRoot, ContainerWorkDir, SSHHostAlias, GHConfigDir, TicketBranch string
	AutoApproveTicketPush, AllowComposeActions, RequireBlindReview                             bool
}
type SessionEndpoint struct {
	SessionID  string `json:"session_id"`
	SocketPath string `json:"socket_path"`
	TCPPort    int    `json:"tcp_port,omitempty"`
	Token      string `json:"token"`
}
type Request struct {
	Tool string   `json:"tool"`
	Args []string `json:"args"`
	Cwd  string   `json:"cwd"`
}
type Response struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Error    string `json:"error,omitempty"`
}
type Broker struct {
	socketDir, gitBin, ghBin string
	audit                    *audit.Store
	execTimeout              time.Duration
	composeRunner            ComposeActionRunner
	pushGate                 PushGateChecker
	prePushPipeline          func(ctx context.Context, spec SessionSpec, repoDir, commitSHA string) error
	tcpLn                    net.Listener
	tcpSrv                   *http.Server
	tcpPort                  int
	mu                       sync.Mutex
	sessions                 map[string]*sessionState
	pending                  map[string]*pendingWrite
}
type sessionState struct {
	spec            SessionSpec
	token, sockPath string
	ln              net.Listener
	srv             *http.Server
}

func New(socketDir string, opts Options) (*Broker, error) {
	cleanDir := filepath.Clean(socketDir)
	if strings.TrimSpace(socketDir) == "" || !filepath.IsAbs(socketDir) {
		return nil, fmt.Errorf("%w: socketDir must be absolute", ErrBadRequest)
	}
	if err := cmp.Or(os.MkdirAll(cleanDir, 0o700), os.Chmod(cleanDir, 0o700)); err != nil {
		return nil, err
	}
	b := &Broker{socketDir: cleanDir, audit: opts.Audit, gitBin: cmp.Or(opts.GitBin, "git"), ghBin: cmp.Or(opts.GHBin, "gh"), execTimeout: cmp.Or(opts.ExecTimeout, 60*time.Second), composeRunner: opts.ComposeRunner, pushGate: opts.PushGate, prePushPipeline: opts.PrePushPipeline, sessions: map[string]*sessionState{}, pending: map[string]*pendingWrite{}}
	if opts.EnableLoopbackTCP {
		tcpLn, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, fmt.Errorf("listen git broker loopback tcp: %w", err)
		}
		b.tcpLn = tcpLn
		b.tcpPort = tcpLn.Addr().(*net.TCPAddr).Port
		tcpAddr := tcpLn.Addr().String()
		mux := http.NewServeMux()
		mux.HandleFunc("POST /v1/sessions/{id}/exec", func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			b.mu.Lock()
			st, ok := b.sessions[id]
			b.mu.Unlock()
			if !ok {
				if b.audit != nil {
					_, _ = b.audit.Append(r.Context(), audit.Event{
						Kind:      audit.KindBrokerDecision,
						SessionID: id,
						Actor:     "git-broker",
						Summary:   "unknown session id on loopback tcp broker",
						Details:   map[string]any{"decision": "deny", "transport": "loopback-tcp"},
					})
				}
				writeJSON(w, http.StatusUnauthorized, Response{ExitCode: 1, Error: ErrUnauthorized.Error()})
				return
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/v1/exec"
			b.serveExec(st, w, r2)
		})
		tcpHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(r.Header.Values("Origin")) > 0 {
				if b.audit != nil {
					_, _ = b.audit.Append(r.Context(), audit.Event{
						Kind:    audit.KindBrokerDecision,
						Actor:   "git-broker",
						Summary: "forbidden origin header on loopback tcp broker",
						Details: map[string]any{"decision": "deny", "transport": "loopback-tcp"},
					})
				}
				writeJSON(w, http.StatusForbidden, Response{ExitCode: 1, Error: ErrForbidden.Error()})
				return
			}
			if r.Host != "broker" && r.Host != tcpAddr {
				if b.audit != nil {
					_, _ = b.audit.Append(r.Context(), audit.Event{
						Kind:    audit.KindBrokerDecision,
						Actor:   "git-broker",
						Summary: "forbidden host header on loopback tcp broker",
						Details: map[string]any{"decision": "deny", "transport": "loopback-tcp"},
					})
				}
				writeJSON(w, http.StatusForbidden, Response{ExitCode: 1, Error: ErrForbidden.Error()})
				return
			}
			mux.ServeHTTP(w, r)
		})
		b.tcpSrv = &http.Server{Handler: tcpHandler, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = b.tcpSrv.Serve(tcpLn) }()
	}
	return b, nil
}
func (b *Broker) StartSession(_ context.Context, spec SessionSpec) (SessionEndpoint, error) {
	cleanRoot := filepath.Clean(spec.ClientRoot)
	fi, err1 := os.Lstat(cleanRoot)
	resolved, err2 := filepath.EvalSymlinks(cleanRoot)
	if !sessionIDRe.MatchString(spec.SessionID) || strings.TrimSpace(spec.ClientRoot) == "" || !filepath.IsAbs(spec.ClientRoot) ||
		(spec.SSHHostAlias != "" && !sshAliasRe.MatchString(spec.SSHHostAlias)) || err1 != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() || err2 != nil || resolved != cleanRoot ||
		(spec.GHConfigDir != "" && (!filepath.IsAbs(spec.GHConfigDir) || strings.ContainsRune(spec.GHConfigDir, 0))) {
		return SessionEndpoint{}, fmt.Errorf("%w: invalid session spec", ErrBadRequest)
	}
	spec.ClientRoot, spec.ContainerWorkDir, spec.GHConfigDir = resolved, cmp.Or(strings.TrimSpace(spec.ContainerWorkDir), "/work"), strings.TrimSpace(spec.GHConfigDir)
	var rawTok [32]byte
	_, _ = rand.Read(rawTok[:])
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.sessions[spec.SessionID]; ok {
		return SessionEndpoint{}, fmt.Errorf("%w: %s", ErrSessionExists, spec.SessionID)
	}
	st := &sessionState{spec: spec, token: fmt.Sprintf("%x", rawTok)}
	if b.tcpLn == nil {
		sockPath := filepath.Join(b.socketDir, spec.SessionID+".sock")
		_ = os.Remove(sockPath)
		ln, err := net.Listen("unix", sockPath)
		if err != nil || os.Chmod(sockPath, 0o600) != nil {
			if ln != nil {
				_ = ln.Close()
			}
			_ = os.Remove(sockPath)
			return SessionEndpoint{}, cmp.Or(err, ErrBadRequest)
		}
		st.sockPath, st.ln = sockPath, ln
		st.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.serveExec(st, w, r) }), ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = st.srv.Serve(ln) }()
	}
	b.sessions[spec.SessionID] = st
	return SessionEndpoint{SessionID: spec.SessionID, SocketPath: st.sockPath, TCPPort: b.tcpPort, Token: st.token}, nil
}
func (b *Broker) StopSession(id string) error {
	b.mu.Lock()
	st, ok := b.sessions[id]
	delete(b.sessions, id)
	b.cancelSessionWritesLocked(id)
	b.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrSessionNotFound, id)
	}
	st.close()
	return nil
}
func (b *Broker) Close() error {
	b.mu.Lock()
	for id, st := range b.sessions {
		b.cancelSessionWritesLocked(id)
		st.close()
	}
	clear(b.sessions)
	tcpSrv, tcpLn := b.tcpSrv, b.tcpLn
	b.tcpSrv, b.tcpLn, b.tcpPort = nil, nil, 0
	b.mu.Unlock()
	if tcpSrv != nil {
		_ = tcpSrv.Close()
	}
	if tcpLn != nil {
		_ = tcpLn.Close()
	}
	return nil
}
func (st *sessionState) close() {
	if st.srv != nil {
		_ = st.srv.Close()
	}
	if st.ln != nil {
		_ = st.ln.Close()
	}
	if st.sockPath != "" {
		_ = os.Remove(st.sockPath)
	}
}
func (b *Broker) emitBrokerAudit(ctx context.Context, st *sessionState, dec, sum string, det map[string]any) {
	if b.audit == nil {
		return
	}
	if det == nil {
		det = map[string]any{}
	}
	det["decision"] = dec
	_, _ = b.audit.Append(ctx, audit.Event{Kind: audit.KindBrokerDecision, ClientID: st.spec.ClientID, SessionID: st.spec.SessionID, Actor: "git-broker", Summary: sum, Details: det})
}
func (b *Broker) serveExec(st *sessionState, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/exec" {
		writeJSON(w, http.StatusNotFound, Response{ExitCode: 1, Error: "not found"})
		return
	}
	auditEv := func(dec, sum string, det map[string]any) { b.emitBrokerAudit(r.Context(), st, dec, sum, det) }
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); !ok || strings.TrimSpace(tok) == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(st.token)) != 1 {
		auditEv("deny", "invalid or missing session token", map[string]any{})
		writeJSON(w, http.StatusUnauthorized, Response{ExitCode: 1, Error: ErrUnauthorized.Error()})
		return
	}
	var req Request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, Response{ExitCode: 1, Error: err.Error()})
		return
	}
	if isWriteRequest(req.Tool, req.Args) {
		b.handleWrite(st, w, r, req)
		return
	}
	if req.Tool == "compose" {
		b.handleCompose(st, w, r, req)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), b.execTimeout)
	defer cancel()
	repoDir, extraFlags, validated, localTargets, relArgs, err := "", []string(nil), req.Args, []string(nil), []string(nil), error(nil)
	if strings.ContainsRune(req.Cwd, 0) || strings.TrimSpace(req.Cwd) == "" || slices.ContainsFunc(req.Args, func(s string) bool { return strings.ContainsRune(s, 0) }) {
		err = fmt.Errorf("%w: invalid cwd or null byte in args", ErrBadRequest)
	} else if repoDir, err = mapAndVerifyPath(st.spec.ClientRoot, st.spec.ContainerWorkDir, "", req.Cwd, true); err == nil {
		isClone := false
		if req.Tool == "git" {
			repoDir, validated, localTargets, relArgs, err = validateGit(req.Args, repoDir, st.spec.ClientRoot, st.spec.ContainerWorkDir)
			isClone = len(validated) > 0 && validated[0] == "clone"
		} else if req.Tool == "gh" && st.spec.GHConfigDir != "" {
			err = validateGH(req.Args)
		} else {
			err = fmt.Errorf("%w: unsupported tool or missing gh_config_dir", ErrForbidden)
		}
		if err == nil {
			if isClone {
				visited := map[string]uint8{}
				for _, tgt := range localTargets {
					if _, _, err = verifyRepo(ctx, b.gitBin, st.spec.ClientRoot, st.spec.ContainerWorkDir, tgt, visited, false); err != nil {
						break
					}
				}
			} else {
				extraFlags, _, err = verifyAndHardenRepo(ctx, b.gitBin, st.spec.ClientRoot, st.spec.ContainerWorkDir, repoDir, localTargets, relArgs)
			}
		}
	}
	if err != nil {
		auditEv("deny", err.Error(), map[string]any{"tool": req.Tool, "args": req.Args})
		writeJSON(w, map[bool]int{true: http.StatusBadRequest, false: http.StatusForbidden}[errors.Is(err, ErrBadRequest)], Response{ExitCode: 1, Error: err.Error()})
		return
	}
	resp := b.execTool(ctx, st.spec, repoDir, req.Tool, extraFlags, validated)
	auditEv("allow", req.Tool+" "+strings.Join(validated, " "), map[string]any{"tool": req.Tool, "exit_code": resp.ExitCode})
	writeJSON(w, http.StatusOK, resp)
}
func (b *Broker) execTool(ctx context.Context, spec SessionSpec, repoDir, tool string, extraFlags, validated []string) Response {
	bin, cmdArgs := b.ghBin, validated
	if tool == "git" {
		bin, cmdArgs = b.gitBin, buildGitArgs(repoDir, spec.SSHHostAlias, extraFlags, validated)
	}
	cmd := exec.CommandContext(ctx, bin, cmdArgs...)
	var stdout, stderr strings.Builder
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = repoDir, sanitizedEnv(tool, spec.ClientRoot, spec.SSHHostAlias, spec.GHConfigDir, extraFlags...), &stdout, &stderr
	exitCode, execErrStr := 0, ""
	if runErr := cmd.Run(); runErr != nil {
		exitCode = 1
		if ee := (*exec.ExitError)(nil); !errors.As(runErr, &ee) {
			execErrStr = runErr.Error()
		} else if ee.ExitCode() > 0 {
			exitCode = ee.ExitCode()
		}
	}
	return Response{ExitCode: exitCode, Stdout: stdout.String(), Stderr: stderr.String(), Error: execErrStr}
}
func parseGitGlobalFlags(args []string, curDir, clientRoot, mount string) (int, string, error) {
	i := 0
	for ; i < len(args); i++ {
		if dir, ok := strings.CutPrefix(args[i], "-C"); ok {
			if dir == "" {
				if i++; i >= len(args) {
					return 0, "", fmt.Errorf("%w: missing -C arg", ErrBadRequest)
				}
				dir = args[i]
			}
			var err error
			if curDir, err = mapAndVerifyPath(clientRoot, mount, curDir, dir, true); err != nil {
				return 0, "", err
			}
		} else if !slices.Contains(safeGitBoolFlags, args[i]) {
			if strings.HasPrefix(args[i], "-") {
				return 0, "", fmt.Errorf("%w: git global flag %q is not allowed", ErrForbidden, args[i])
			}
			break
		}
	}
	return i, curDir, nil
}
func validateGitRemoteArg(a, curDir, clientRoot, mount string) (string, []string, []string, error) {
	if strings.Contains(a, "::") || strings.HasPrefix(a, "~") {
		return "", nil, nil, fmt.Errorf("%w: git argument %q is not allowed", ErrForbidden, a)
	}
	if strings.HasPrefix(strings.ToLower(a), "file://") {
		rest := a[7:]
		if len(rest) >= 10 && strings.EqualFold(rest[:10], "localhost/") {
			rest = rest[9:]
		}
		targets, resolved, err := verifyLocalRemoteCandidates(clientRoot, mount, "", rest, true)
		if err != nil {
			return "", nil, nil, err
		}
		return "file://" + resolved, targets, nil, nil
	}
	if !strings.Contains(a, "://") {
		if hasDotDotSegment(a) {
			return "", nil, nil, fmt.Errorf("%w: path traversal not allowed in %q", ErrForbidden, a)
		}
		isPath := strings.HasPrefix(a, "/")
		targets, resolved, err := verifyLocalRemoteCandidates(clientRoot, mount, curDir, a, isPath)
		if err != nil {
			return "", nil, nil, err
		}
		var relArgs []string
		if m := filepath.Clean(mount); mount != "" && (a == m || strings.HasPrefix(a, m+"/")) {
			a = resolved
		} else if !filepath.IsAbs(a) {
			relArgs = append(relArgs, a)
		}
		return a, targets, relArgs, nil
	}
	return a, nil, nil, nil
}
func validateGit(args []string, curDir, clientRoot, mount string) (_ string, _ []string, _ []string, _ []string, err error) {
	i, curDir, err := parseGitGlobalFlags(args, curDir, clientRoot, mount)
	if err != nil {
		return "", nil, nil, nil, err
	}
	if i >= len(args) || !slices.Contains(allowedGitSubcmds, args[i]) {
		return "", nil, nil, nil, fmt.Errorf("%w: git subcommand is not allowed", ErrForbidden)
	}
	sub, afterDashDash, localTargets, relArgs := slices.Clone(args[i:]), false, []string(nil), []string(nil)
	isClone := sub[0] == "clone"
	isBareClone := false
	cloneRawRemote := ""
	posIdx := 0
	for j := 1; j < len(sub); j++ {
		a := sub[j]
		if !afterDashDash && a == "--" {
			afterDashDash = true
		} else if isClone && !afterDashDash && strings.HasPrefix(a, "-") {
			nextIdx, ferr := consumeAllowedCloneFlag(sub, j)
			if ferr != nil {
				return "", nil, nil, nil, ferr
			}
			if a == "--bare" || a == "--mirror" {
				isBareClone = true
			}
			j = nextIdx
			continue
		} else if (!afterDashDash && strings.HasPrefix(a, "-") && (strings.HasPrefix(a, "-u") || strings.HasPrefix(a, "--u") || strings.HasPrefix(a, "--rec") || (strings.HasPrefix(a, "--e") && a != "--exit-code") || isForbiddenPullFlag(sub[0], a))) ||
			((afterDashDash || !strings.HasPrefix(a, "-")) && (strings.Contains(a, "::") || strings.HasPrefix(a, "~"))) {
			return "", nil, nil, nil, fmt.Errorf("%w: git argument %q is not allowed", ErrForbidden, a)
		} else if !afterDashDash && strings.HasPrefix(a, "-") {
			continue
		} else if isClone && posIdx >= 1 {
			dest, derr := validateCloneDest(a, curDir, clientRoot, mount)
			if derr != nil {
				return "", nil, nil, nil, derr
			}
			sub[j] = dest
			posIdx++
		} else {
			if isClone && posIdx == 0 {
				cloneRawRemote = a
			}
			newArg, targets, rels, err := validateGitRemoteArg(a, curDir, clientRoot, mount)
			if err != nil {
				return "", nil, nil, nil, err
			}
			sub[j] = newArg
			localTargets = append(localTargets, targets...)
			relArgs = append(relArgs, rels...)
			posIdx++
		}
	}
	if isClone && posIdx == 0 {
		return "", nil, nil, nil, fmt.Errorf("%w: git clone requires a repository argument", ErrBadRequest)
	}
	if isClone && posIdx > 2 {
		return "", nil, nil, nil, fmt.Errorf("%w: too many arguments for git clone", ErrBadRequest)
	}
	if isClone && posIdx == 1 {
		defaultDest, derr := deriveCloneDest(cloneRawRemote, isBareClone)
		if derr != nil {
			return "", nil, nil, nil, derr
		}
		dest, verr := validateCloneDest(defaultDest, curDir, clientRoot, mount)
		if verr != nil {
			return "", nil, nil, nil, verr
		}
		sub = append(sub, dest)
	}
	return curDir, sub, localTargets, relArgs, nil
}

var (
	allowedCloneBoolFlags = []string{
		"-q", "--quiet", "-v", "--verbose", "--progress", "--no-progress",
		"-n", "--no-checkout", "--bare", "--mirror",
		"--single-branch", "--no-single-branch", "--no-tags", "--tags",
		"--no-hardlinks", "--no-local", "--no-recurse-submodules", "--sparse",
		"-4", "--ipv4", "-6", "--ipv6", "--reject-shallow", "--no-reject-shallow",
	}
	allowedCloneIntFlags = []string{"--depth", "-j", "--jobs"}
	allowedCloneStrFlags = []string{"-b", "--branch", "-o", "--origin", "--shallow-since", "--shallow-exclude"}
)

func consumeAllowedCloneFlag(sub []string, idx int) (int, error) {
	a := sub[idx]
	if slices.Contains(allowedCloneBoolFlags, a) {
		return idx, nil
	}
	flagName, val, hasEq := strings.Cut(a, "=")
	nextIdx := idx
	isIntFlag := slices.Contains(allowedCloneIntFlags, flagName)
	isStrFlag := slices.Contains(allowedCloneStrFlags, flagName)
	if !hasEq && !isIntFlag && !isStrFlag {
		for _, short := range []string{"-b", "-o", "-j"} {
			if rest, ok := strings.CutPrefix(a, short); ok && rest != "" {
				flagName, val, hasEq = short, rest, true
				isIntFlag = short == "-j"
				isStrFlag = !isIntFlag
				break
			}
		}
	}
	if !isIntFlag && !isStrFlag {
		return 0, fmt.Errorf("%w: git clone flag %q is not allowed", ErrForbidden, a)
	}
	if !hasEq {
		if idx+1 >= len(sub) {
			return 0, fmt.Errorf("%w: missing value for git clone flag %q", ErrBadRequest, flagName)
		}
		nextIdx = idx + 1
		val = sub[nextIdx]
	}
	if isIntFlag {
		n, err := strconv.Atoi(val)
		if err != nil || n <= 0 || strconv.Itoa(n) != val {
			return 0, fmt.Errorf("%w: invalid integer value %q for git clone flag %q", ErrBadRequest, val, flagName)
		}
		return nextIdx, nil
	}
	if val == "" || strings.HasPrefix(val, "-") || strings.HasPrefix(val, "~") || strings.Contains(val, "::") || hasControlByte(val) {
		return 0, fmt.Errorf("%w: invalid value %q for git clone flag %q", ErrBadRequest, val, flagName)
	}
	return nextIdx, nil
}

func hasControlByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
func deriveCloneDest(rawRemote string, bare bool) (string, error) {
	s := strings.TrimRight(rawRemote, "/")
	if strings.HasSuffix(s, "/.git") {
		s = strings.TrimRight(strings.TrimSuffix(s, "/.git"), "/")
	}
	if s == "" || s == "." || s == ".." || s == ".git" {
		return "", fmt.Errorf("%w: cannot derive clone destination from %q; specify an explicit destination", ErrForbidden, rawRemote)
	}
	var base string
	if idx := strings.Index(s, "://"); idx >= 0 {
		rest := s[idx+3:]
		lastSlash := strings.LastIndexByte(rest, '/')
		if lastSlash < 0 {
			return "", fmt.Errorf("%w: cannot derive clone destination from %q; specify an explicit destination", ErrForbidden, rawRemote)
		}
		base = rest[lastSlash+1:]
	} else if lastSep := strings.LastIndexAny(s, "/:"); lastSep >= 0 {
		base = s[lastSep+1:]
	} else {
		base = s
	}
	if !bare {
		base = strings.TrimSuffix(base, ".git")
	}
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, "/\\\x00") || hasControlByte(base) {
		return "", fmt.Errorf("%w: cannot derive clone destination from %q; specify an explicit destination", ErrForbidden, rawRemote)
	}
	if bare && !strings.HasSuffix(base, ".git") {
		base += ".git"
	}
	return base, nil
}
func validateCloneDest(raw, curDir, clientRoot, mount string) (string, error) {
	if strings.TrimSpace(raw) == "" || strings.ContainsRune(raw, 0) || strings.HasPrefix(raw, "~") || hasDotDotSegment(raw) {
		return "", fmt.Errorf("%w: invalid clone destination %q", ErrForbidden, raw)
	}
	hostPath := resolveHostCandUncleaned(clientRoot, mount, curDir, raw)
	if !filepath.IsAbs(hostPath) {
		return "", fmt.Errorf("%w: clone destination %q must stay inside client root", ErrForbidden, raw)
	}
	clean := filepath.Clean(hostPath)
	parent, err := filepath.EvalSymlinks(filepath.Dir(clean))
	if err != nil {
		return "", fmt.Errorf("%w: clone destination parent does not exist: %q", ErrForbidden, raw)
	}
	if rel, rerr := filepath.Rel(clientRoot, parent); rerr != nil || (rel != "." && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel))) {
		return "", fmt.Errorf("%w: clone destination escapes client root", ErrForbidden)
	}
	target := filepath.Join(parent, filepath.Base(clean))
	if fi, lerr := os.Lstat(target); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: clone destination %q must not be a symlink", ErrForbidden, raw)
	}
	return target, nil
}
func isForbiddenPullFlag(subcmd, a string) bool {
	if subcmd != "pull" {
		return false
	}
	if strings.HasPrefix(a, "--str") || (!strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 's')) {
		return true
	}
	if _, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(a, "--reb") && strings.HasPrefix(v, "i") {
		return true
	}
	return !strings.HasPrefix(a, "--") && (strings.Contains(a[1:], "ri") || strings.Contains(a[1:], "r=i"))
}
func validateGH(args []string) error {
	if len(args) < 2 || !slices.Contains(allowedGHSubcmds, args[0]+" "+args[1]) {
		return fmt.Errorf("%w: gh subcommand is not allowed", ErrForbidden)
	}
	isRunList := args[0] == "run" && args[1] == "list"
	for i := 2; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == "-w" && isRunList {
			if i++; i >= len(args) {
				return fmt.Errorf("%w: missing value for -w", ErrBadRequest)
			}
			continue
		}
		if a == "--web" || strings.HasPrefix(a, "--web=") || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a[1:], 'w')) {
			return fmt.Errorf("%w: gh flag %q is not allowed", ErrForbidden, a)
		}
	}
	return nil
}
func buildGitArgs(repoDir, alias string, extra, sub []string) []string {
	args := append([]string{"-C", repoDir}, staticSafeFlags...)
	if alias == "" {
		return append(append(args, "-c", "core.sshCommand=false"), append(extra, sub...)...)
	}
	args = append(args, "-c", "ssh.variant=simple", "-c", fmt.Sprintf(`core.sshCommand=sh -c 'h="$1"; shift; case "$h" in "$0"|"git@$0") exec ssh -o BatchMode=yes -o IdentitiesOnly=yes -- "$h" "$@" ;; *) echo "forbidden ssh host: $h" >&2; exit 1 ;; esac' %s`, alias),
		"-c", fmt.Sprintf("url.git@%s:.insteadOf=git@github.com:", alias), "-c", fmt.Sprintf("url.ssh://git@%s/.insteadOf=ssh://git@github.com/", alias))
	return append(append(args, extra...), sub...)
}
func sanitizedEnv(tool, clientRoot, sshHostAlias, ghConfigDir string, extraFlags ...string) []string {
	env := []string{"PATH=" + cmp.Or(os.Getenv("PATH"), "/usr/bin:/bin"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_EDITOR=false", "GIT_SEQUENCE_EDITOR=false", "GH_PROMPT_DISABLED=1"}
	if ceiling := filepath.Dir(clientRoot); ceiling != "" && ceiling != clientRoot {
		env = append(env, "GIT_CEILING_DIRECTORIES="+ceiling)
	}
	for _, k := range append([]string{"TMPDIR", "LANG", "LC_ALL"}, map[bool][]string{true: {"HOME", "SSH_AUTH_SOCK"}}[tool == "git" && sshHostAlias != ""]...) {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	if tool == "gh" && ghConfigDir != "" {
		cfgs := slices.Clone(ghGitConfigs)
		for i := 0; i+1 < len(extraFlags); i += 2 {
			if extraFlags[i] == "-c" {
				k, v, _ := strings.Cut(extraFlags[i+1], "=")
				cfgs = append(cfgs, [2]string{k, v})
			}
		}
		env = append(env, "GH_CONFIG_DIR="+filepath.Clean(ghConfigDir), fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(cfgs)))
		for i, kv := range cfgs {
			env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]))
		}
	}
	return env
}
func writeJSON(w http.ResponseWriter, status int, v Response) { writeAnyJSON(w, status, v) }
func writeAnyJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
