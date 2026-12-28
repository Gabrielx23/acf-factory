package gitbroker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

var composeServiceNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ComposeActionRunner executes allowlisted compose service actions scoped strictly to spec.ClientID and spec.SessionID.
type ComposeActionRunner interface {
	RunComposeAction(ctx context.Context, spec SessionSpec, action, service, repoDir string) (Response, error)
}

// ComposeActionFunc adapts a function to ComposeActionRunner.
type ComposeActionFunc func(ctx context.Context, spec SessionSpec, action, service, repoDir string) (Response, error)

func (f ComposeActionFunc) RunComposeAction(ctx context.Context, spec SessionSpec, action, service, repoDir string) (Response, error) {
	return f(ctx, spec, action, service, repoDir)
}

// ValidateComposeArgs validates allowlisted `compose restart <service>` or `compose rebuild <service>` arguments.
func ValidateComposeArgs(args []string) (string, string, error) {
	if len(args) != 2 {
		return "", "", fmt.Errorf("%w: compose requires exactly <restart|rebuild> <service>", ErrForbidden)
	}
	action, service := args[0], args[1]
	if action != "restart" && action != "rebuild" {
		return "", "", fmt.Errorf("%w: compose action %q is not allowed", ErrForbidden, action)
	}
	if !composeServiceNameRe.MatchString(service) {
		return "", "", fmt.Errorf("%w: invalid compose service %q", ErrForbidden, service)
	}
	return action, service, nil
}

func (b *Broker) handleCompose(st *sessionState, w http.ResponseWriter, r *http.Request, req Request) {
	auditEv := func(dec, sum string, det map[string]any) { b.emitBrokerAudit(r.Context(), st, dec, sum, det) }
	if !st.spec.AllowComposeActions {
		auditEv("deny", "compose actions not allowed by client profile", map[string]any{"tool": "compose", "args": req.Args})
		writeJSON(w, http.StatusForbidden, Response{ExitCode: 1, Error: fmt.Errorf("%w: compose actions not allowed by client profile", ErrForbidden).Error()})
		return
	}
	if strings.ContainsRune(req.Cwd, 0) || strings.TrimSpace(req.Cwd) == "" || slices.ContainsFunc(req.Args, func(s string) bool { return strings.ContainsRune(s, 0) }) {
		auditEv("deny", "invalid cwd or null byte in compose args", map[string]any{"tool": "compose"})
		writeJSON(w, http.StatusBadRequest, Response{ExitCode: 1, Error: fmt.Errorf("%w: invalid cwd or null byte in args", ErrBadRequest).Error()})
		return
	}
	repoDir, err := mapAndVerifyPath(st.spec.ClientRoot, st.spec.ContainerWorkDir, "", req.Cwd, true)
	if err != nil {
		status := http.StatusForbidden
		if errors.Is(err, ErrBadRequest) {
			status = http.StatusBadRequest
		}
		auditEv("deny", err.Error(), map[string]any{"tool": "compose", "args": req.Args})
		writeJSON(w, status, Response{ExitCode: 1, Error: err.Error()})
		return
	}
	action, service, err := ValidateComposeArgs(req.Args)
	if err != nil {
		auditEv("deny", err.Error(), map[string]any{"tool": "compose", "args": req.Args})
		writeJSON(w, http.StatusForbidden, Response{ExitCode: 1, Error: err.Error()})
		return
	}
	if b.composeRunner == nil {
		auditEv("deny", "compose runner not configured", map[string]any{"tool": "compose", "action": action, "service": service})
		writeJSON(w, http.StatusForbidden, Response{ExitCode: 1, Error: fmt.Errorf("%w: compose runner not configured", ErrForbidden).Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), b.execTimeout)
	defer cancel()
	resp, err := b.composeRunner.RunComposeAction(ctx, st.spec, action, service, repoDir)
	if err != nil {
		auditEv("deny", err.Error(), map[string]any{"tool": "compose", "action": action, "service": service})
		writeJSON(w, http.StatusForbidden, Response{ExitCode: 1, Error: err.Error()})
		return
	}
	auditEv("allow", "compose "+action+" "+service, map[string]any{"tool": "compose", "action": action, "service": service, "exit_code": resp.ExitCode})
	writeJSON(w, http.StatusOK, resp)
}
