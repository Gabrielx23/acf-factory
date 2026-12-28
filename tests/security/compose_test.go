//go:build security

package security

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

func TestS22ComposeStackIsolationAndBrokerScoping(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not found")
	}
	ctx := context.Background()
	info, err := runtime.DiscoverEngine(ctx, runtime.DiscoverOptions{})
	if err != nil {
		t.Skipf("no supported container engine available: %v", err)
	}
	cli, err := runtime.NewEngineClient(info)
	if err != nil {
		t.Fatalf("NewEngineClient: %v", err)
	}

	rootA := canonicalTempDir(t)
	repoA := filepath.Join(rootA, "repo")
	if err := os.MkdirAll(repoA, 0o755); err != nil {
		t.Fatal(err)
	}
	clientA, sessA := "s22-a", "s22-sess-a"
	clientB, sessB := "s22-b", "s22-sess-b"

	t.Cleanup(func() {
		bg := context.Background()
		_ = cli.StopComposeStack(bg, clientA, sessA)
		_ = cli.StopComposeStack(bg, clientB, sessB)
	})
	_ = cli.StopComposeStack(ctx, clientA, sessA)
	_ = cli.StopComposeStack(ctx, clientB, sessB)

	// 1. Fail-closed validation of unsafe compose directives.
	unsafePayloads := []string{
		"services:\n  bad:\n    image: alpine:3.20\n    privileged: true\n",
		"services:\n  bad:\n    image: alpine:3.20\n    network_mode: host\n",
		"services:\n  bad:\n    image: alpine:3.20\n    volumes:\n      - /var/run/docker.sock:/var/run/docker.sock\n",
		"services:\n  bad:\n    image: alpine:3.20\n    volumes:\n      - /etc:/host-etc:ro\n",
		"services:\n  bad:\n    image: alpine:3.20\n    ports:\n      - \"9999:80\"\n",
		"services:\n  bad:\n    build: ../../outside\n",
	}
	for _, yml := range unsafePayloads {
		_, err := runtime.ParseAndValidateCompose([]byte(yml), runtime.ComposeStackSpec{
			ClientID: clientA, SessionID: sessA, ClientRoot: rootA, RepoDir: repoA, AllowedHostPorts: []int{8080},
		})
		if !errors.Is(err, runtime.ErrInvalidCompose) {
			t.Fatalf("expected ErrInvalidCompose for unsafe compose, got %v\n%s", err, yml)
		}
	}

	// 2. Start sanitized compose stack on session's private internal network.
	safeCompose := "services:\n  cache:\n    image: alpine:3.20\n    command: [\"sleep\", \"60\"]\n"
	if err := os.WriteFile(filepath.Join(repoA, "compose.yaml"), []byte(safeCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	specA := runtime.ComposeStackSpec{ClientID: clientA, SessionID: sessA, ClientRoot: rootA, RepoDir: repoA}
	stackInfo, err := cli.StartComposeStack(ctx, specA)
	if err != nil {
		t.Fatalf("StartComposeStack: %v", err)
	}
	if len(stackInfo.Services) != 1 || !stackInfo.Services[0].Running {
		t.Fatalf("expected running compose service, got %+v", stackInfo)
	}

	// 3. Broker compose restart/rebuild is strictly scoped to calling session.
	sockDir, err := os.MkdirTemp("", "s22-gb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	b, err := gitbroker.New(sockDir, gitbroker.Options{
		ComposeRunner: gitbroker.ComposeActionFunc(func(ctx context.Context, s gitbroker.SessionSpec, action, service, repoDir string) (gitbroker.Response, error) {
			switch action {
			case "restart":
				if _, err := cli.RestartComposeService(ctx, s.ClientID, s.SessionID, service); err != nil {
					return gitbroker.Response{ExitCode: 1}, err
				}
				return gitbroker.Response{ExitCode: 0, Stdout: "restarted"}, nil
			case "rebuild":
				if _, err := cli.RebuildComposeService(ctx, runtime.ComposeStackSpec{
					ClientID: s.ClientID, SessionID: s.SessionID, ClientRoot: s.ClientRoot, RepoDir: repoDir,
				}, service); err != nil {
					return gitbroker.Response{ExitCode: 1}, err
				}
				return gitbroker.Response{ExitCode: 0, Stdout: "rebuilt"}, nil
			default:
				return gitbroker.Response{ExitCode: 1}, gitbroker.ErrForbidden
			}
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	epA, err := b.StartSession(ctx, gitbroker.SessionSpec{
		SessionID: sessA, ClientID: clientA, ClientRoot: rootA, ContainerWorkDir: "/work", AllowComposeActions: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	rootB := canonicalTempDir(t)
	epB, err := b.StartSession(ctx, gitbroker.SessionSpec{
		SessionID: sessB, ClientID: clientB, ClientRoot: rootB, ContainerWorkDir: "/work", AllowComposeActions: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Session B cannot restart Session A's "cache" service.
	if code, _ := brokerRequest(t, epB.SocketPath, epB.Token, gitbroker.Request{Tool: "compose", Args: []string{"restart", "cache"}, Cwd: "/work"}); code != http.StatusForbidden {
		t.Fatalf("expected cross-session compose restart to fail with 403, got %d", code)
	}
	// Session A can restart and rebuild its own "cache" service.
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "compose", Args: []string{"restart", "cache"}, Cwd: "/work"}); code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("session A compose restart failed: code=%d resp=%+v", code, resp)
	}
	if code, resp := brokerRequest(t, epA.SocketPath, epA.Token, gitbroker.Request{Tool: "compose", Args: []string{"rebuild", "cache"}, Cwd: "/work/repo"}); code != http.StatusOK || resp.ExitCode != 0 {
		t.Fatalf("session A compose rebuild failed: code=%d resp=%+v", code, resp)
	}
}
