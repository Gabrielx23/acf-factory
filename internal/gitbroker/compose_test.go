package gitbroker

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/audit"
)

func TestBrokerComposeActionsAllowAndAudit(t *testing.T) {
	ctx := context.Background()
	store, err := audit.Open(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var calls []string
	runner := ComposeActionFunc(func(_ context.Context, spec SessionSpec, action, service, repoDir string) (Response, error) {
		calls = append(calls, spec.ClientID+"/"+spec.SessionID+"/"+action+"/"+service+"/"+repoDir)
		return Response{ExitCode: 0, Stdout: action + " " + service + " ok"}, nil
	})

	b, err := New(newSocketDir(t), Options{Audit: store, ComposeRunner: runner})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	rootA := canonicalTempDir(t)
	epA, err := b.StartSession(ctx, SessionSpec{
		SessionID: "sess-a", ClientID: "client-a", ClientRoot: rootA, ContainerWorkDir: "/work", AllowComposeActions: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	code, resp := callBroker(t, epA.SocketPath, epA.Token, Request{Tool: "compose", Args: []string{"restart", "api"}, Cwd: "/work"})
	if code != http.StatusOK || resp.ExitCode != 0 || resp.Stdout != "restart api ok" {
		t.Fatalf("compose restart failed: code=%d resp=%+v", code, resp)
	}
	code, resp = callBroker(t, epA.SocketPath, epA.Token, Request{Tool: "compose", Args: []string{"rebuild", "api"}, Cwd: "/work"})
	if code != http.StatusOK || resp.ExitCode != 0 || resp.Stdout != "rebuild api ok" {
		t.Fatalf("compose rebuild failed: code=%d resp=%+v", code, resp)
	}

	want := "client-a/sess-a/restart/api/" + rootA
	if len(calls) != 2 || calls[0] != want || calls[1] != "client-a/sess-a/rebuild/api/"+rootA {
		t.Fatalf("unexpected runner calls: %v", calls)
	}

	evs, err := store.Query(ctx, audit.Filter{ClientID: "client-a", Kind: audit.KindBrokerDecision})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Details["decision"] != "allow" || evs[1].Details["decision"] != "allow" {
		t.Fatalf("expected 2 allow broker_decision audit events, got %+v", evs)
	}
}

func TestBrokerComposeRejectsDisallowedProfileArgsAndPaths(t *testing.T) {
	ctx := context.Background()
	store, err := audit.Open(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	runnerCalled := false
	runner := ComposeActionFunc(func(_ context.Context, _ SessionSpec, _, _, _ string) (Response, error) {
		runnerCalled = true
		return Response{ExitCode: 0}, nil
	})
	b, err := New(newSocketDir(t), Options{Audit: store, ComposeRunner: runner})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	rootA := canonicalTempDir(t)
	rootB := canonicalTempDir(t)
	epAllowed, err := b.StartSession(ctx, SessionSpec{
		SessionID: "sess-allow", ClientID: "client-a", ClientRoot: rootA, ContainerWorkDir: "/work", AllowComposeActions: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	epDenied, err := b.StartSession(ctx, SessionSpec{
		SessionID: "sess-deny", ClientID: "client-b", ClientRoot: rootB, ContainerWorkDir: "/work", AllowComposeActions: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	code, _ := callBroker(t, epDenied.SocketPath, epDenied.Token, Request{Tool: "compose", Args: []string{"restart", "api"}, Cwd: "/work"})
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 when AllowComposeActions=false, got %d", code)
	}

	badArgs := [][]string{
		{"up"},
		{"down", "api"},
		{"exec", "api"},
		{"restart"},
		{"restart", "api", "--force"},
		{"restart", "../other"},
		{"restart", "api;id"},
		{"-f", "compose.yaml", "restart", "api"},
	}
	for _, args := range badArgs {
		code, _ := callBroker(t, epAllowed.SocketPath, epAllowed.Token, Request{Tool: "compose", Args: args, Cwd: "/work"})
		if code != http.StatusForbidden {
			t.Fatalf("expected 403 for args %v, got %d", args, code)
		}
	}

	code, _ = callBroker(t, epAllowed.SocketPath, epAllowed.Token, Request{Tool: "compose", Args: []string{"restart", "api"}, Cwd: "/etc"})
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for cwd outside root, got %d", code)
	}
	if runnerCalled {
		t.Fatal("compose runner should never be called on rejected requests")
	}

	evs, err := store.Query(ctx, audit.Filter{ClientID: "client-b", Kind: audit.KindBrokerDecision})
	if err != nil || len(evs) != 1 || evs[0].Details["decision"] != "deny" {
		t.Fatalf("expected deny audit event for client-b, got %+v (err=%v)", evs, err)
	}
}

func TestBrokerComposeRunnerErrorDeniedAndAudited(t *testing.T) {
	ctx := context.Background()
	b, err := New(newSocketDir(t), Options{
		ComposeRunner: ComposeActionFunc(func(_ context.Context, _ SessionSpec, _, _, _ string) (Response, error) {
			return Response{}, errors.New("service not in session")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	ep, err := b.StartSession(ctx, SessionSpec{
		SessionID: "sess-err", ClientID: "client-a", ClientRoot: canonicalTempDir(t), ContainerWorkDir: "/work", AllowComposeActions: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, resp := callBroker(t, ep.SocketPath, ep.Token, Request{Tool: "compose", Args: []string{"restart", "api"}, Cwd: "/work"})
	if code != http.StatusForbidden || resp.Error == "" {
		t.Fatalf("expected 403 on runner error, got code=%d resp=%+v", code, resp)
	}
}
