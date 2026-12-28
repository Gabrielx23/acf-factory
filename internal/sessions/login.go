package sessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Gabrielx23/acf-factory/internal/clients"
)

type LoginState string

const (
	LoginStateAuthenticated LoginState = "authenticated"
	LoginStateLogInAgain    LoginState = "log in again"
)

var ErrSharedLoginVolume = errors.New("login volume is shared with another client")

// SharedAccountWarning records that a client's login volume is referenced by other client profiles.
type SharedAccountWarning struct {
	ClientID       string          `json:"client_id"`
	OtherClientIDs []string        `json:"other_client_ids"`
	Harness        clients.Harness `json:"harness"`
	LoginVolume    string          `json:"login_volume"`
}

// LoginSessionResult returns the started login session and any shared-account warning for audit logging.
type LoginSessionResult struct {
	Session       Session               `json:"session"`
	SharedWarning *SharedAccountWarning `json:"shared_warning,omitempty"`
}

// LoginStatus reports whether a client's harness login volume holds a valid token.
type LoginStatus struct {
	ClientID    string          `json:"client_id"`
	Harness     clients.Harness `json:"harness"`
	LoginVolume string          `json:"login_volume"`
	HasToken    bool            `json:"has_token"`
	State       LoginState      `json:"state"`
	Message     string          `json:"message,omitempty"`
}

// LoginStatusProber is an optional Runtime capability to inspect login volume state without touching host configs.
type LoginStatusProber interface {
	ProbeLoginStatus(ctx context.Context, clientID string, harness string, loginVolume string) (hasToken bool, expired bool, err error)
}

// StartLoginSession starts an ephemeral interactive login container mounting only the client's login volume.
func (m *Manager) StartLoginSession(ctx context.Context, clientID string, harness clients.Harness, confirmShared bool) (LoginSessionResult, error) {
	rec, resolvedHarness, loginVol, err := m.resolveLoginTarget(clientID, harness)
	if err != nil {
		return LoginSessionResult{}, err
	}

	warn, err := m.detectSharedLoginVolume(rec.Profile.ID, resolvedHarness, loginVol)
	if err != nil {
		return LoginSessionResult{}, err
	}
	if warn != nil && !confirmShared {
		return LoginSessionResult{SharedWarning: warn}, fmt.Errorf(
			"%w: login volume %q for harness %q is shared with [%s]",
			ErrSharedLoginVolume, loginVol, resolvedHarness, strings.Join(warn.OtherClientIDs, ", "),
		)
	}

	cmd, env := loginCommandAndEnv(resolvedHarness)
	sess, err := m.Start(ctx, StartRequest{
		ClientID:  rec.Profile.ID,
		Harness:   resolvedHarness,
		TicketID:  "login-" + string(resolvedHarness),
		ReadOnly:  true,
		Env:       env,
		Cmd:       cmd,
		Tty:       true,
		OpenStdin: true,
	})
	if err != nil {
		return LoginSessionResult{SharedWarning: warn}, err
	}
	if warn != nil && confirmShared && m.onSharedAccountWarning != nil {
		warnCopy := *warn
		warnCopy.OtherClientIDs = slices.Clone(warn.OtherClientIDs)
		m.onSharedAccountWarning(ctx, warnCopy)
	}
	return LoginSessionResult{Session: sess, SharedWarning: warn}, nil
}

// CheckLoginStatus checks whether the client's harness login volume is authenticated or requires re-login.
func (m *Manager) CheckLoginStatus(ctx context.Context, clientID string, harness clients.Harness) (LoginStatus, error) {
	rec, resolvedHarness, loginVol, err := m.resolveLoginTarget(clientID, harness)
	if err != nil {
		return LoginStatus{}, err
	}

	status := LoginStatus{
		ClientID:    rec.Profile.ID,
		Harness:     resolvedHarness,
		LoginVolume: loginVol,
		HasToken:    false,
		State:       LoginStateLogInAgain,
		Message:     string(LoginStateLogInAgain),
	}

	prober, ok := m.rt.(LoginStatusProber)
	if !ok {
		return status, nil
	}
	hasToken, expired, err := prober.ProbeLoginStatus(ctx, rec.Profile.ID, string(resolvedHarness), loginVol)
	if err != nil {
		return status, err
	}
	if hasToken && !expired {
		status.HasToken = true
		status.State = LoginStateAuthenticated
		status.Message = ""
	}
	return status, nil
}

// HasLoginToken reports whether the client's harness login volume currently holds an active token.
func (m *Manager) HasLoginToken(ctx context.Context, clientID string, harness clients.Harness) (bool, error) {
	status, err := m.CheckLoginStatus(ctx, clientID, harness)
	if err != nil {
		return false, err
	}
	return status.HasToken, nil
}

func (m *Manager) resolveLoginTarget(clientID string, harness clients.Harness) (clients.Record, clients.Harness, string, error) {
	id := strings.TrimSpace(clientID)
	if id == "" {
		return clients.Record{}, "", "", fmt.Errorf("%w: client_id is required", ErrInvalidRequest)
	}
	rec, err := m.store.Get(id)
	if err != nil {
		return clients.Record{}, "", "", err
	}
	if rec.Broken {
		return clients.Record{}, "", "", fmt.Errorf("%w: client %q: %s", ErrClientBroken, rec.Profile.ID, rec.BrokenReason)
	}
	resolved := cmp.Or(clients.Harness(strings.TrimSpace(string(harness))), rec.Profile.DefaultHarness)
	if resolved != clients.HarnessClaude && resolved != clients.HarnessAgy {
		return clients.Record{}, "", "", fmt.Errorf("%w: unsupported harness %q", ErrInvalidRequest, resolved)
	}
	loginVol := strings.TrimSpace(rec.Profile.LoginVolumes[resolved])
	if loginVol == "" {
		return clients.Record{}, "", "", fmt.Errorf("%w: client %q has no login volume for harness %q", ErrInvalidRequest, rec.Profile.ID, resolved)
	}
	return rec, resolved, loginVol, nil
}

func (m *Manager) detectSharedLoginVolume(clientID string, harness clients.Harness, loginVol string) (*SharedAccountWarning, error) {
	recs, err := m.store.List()
	if err != nil {
		return nil, err
	}
	var otherIDs []string
	for _, r := range recs {
		if r.Profile.ID == clientID {
			continue
		}
		for _, v := range r.Profile.LoginVolumes {
			if strings.TrimSpace(v) == loginVol {
				otherIDs = append(otherIDs, r.Profile.ID)
				break
			}
		}
	}
	if len(otherIDs) == 0 {
		return nil, nil
	}
	slices.Sort(otherIDs)
	return &SharedAccountWarning{
		ClientID:       clientID,
		OtherClientIDs: otherIDs,
		Harness:        harness,
		LoginVolume:    loginVol,
	}, nil
}

func loginCommandAndEnv(harness clients.Harness) ([]string, map[string]string) {
	switch harness {
	case clients.HarnessAgy:
		return []string{"sh", "-lc", "agy login --no-browser || exec sh -i"}, map[string]string{
			"DBUS_SESSION_BUS_ADDRESS": "",
		}
	default:
		return []string{"sh", "-lc", "claude auth login || exec sh -i"}, nil
	}
}
