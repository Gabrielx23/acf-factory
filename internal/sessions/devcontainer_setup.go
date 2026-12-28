package sessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Gabrielx23/acf-factory/internal/clients"
)

const (
	devcontainerDir           = ".devcontainer"
	devcontainerFile          = "devcontainer.json"
	DevcontainerRelPath       = devcontainerDir + "/" + devcontainerFile
	devcontainerSetupTicketID = "devcontainer-setup"

	// DevcontainerSetupPrompt is the fixed task prompt passed to the harness in one-off setup sessions.
	DevcontainerSetupPrompt = "Inspect the repository in the current working directory and create .devcontainer/devcontainer.json for human review, matching the project's language, toolchain, and dependencies. Do not run git commit, git push, or modify git history; leave all changes uncommitted."
)

var ErrDevcontainerExists = errors.New("devcontainer.json already exists")

type devcontainerSetupConfig struct {
	regenerate bool
}

// DevcontainerSetupOption customizes a one-off devcontainer setup session launch.
type DevcontainerSetupOption func(*devcontainerSetupConfig)

// WithRegenerate allows launching a devcontainer setup session even when .devcontainer/devcontainer.json already exists.
func WithRegenerate() DevcontainerSetupOption {
	return func(c *devcontainerSetupConfig) {
		c.regenerate = true
	}
}

// HasDevcontainer reports whether <clientRoot>/<repoRelPath>/.devcontainer/devcontainer.json exists as a regular file confined within the repository directory.
func HasDevcontainer(clientRoot, repoRelPath string) (bool, error) {
	_, hostWorkDir, _, err := resolveWorkDir(clientRoot, repoRelPath)
	if err != nil {
		return false, err
	}
	resolvedDir, dirInfo, exists, err := resolveConfined(hostWorkDir, filepath.Join(hostWorkDir, devcontainerDir), devcontainerDir)
	if err != nil || !exists {
		return false, err
	}
	if !dirInfo.IsDir() {
		return false, fmt.Errorf("%w: %s must be a directory", ErrInvalidRequest, devcontainerDir)
	}
	_, fileInfo, exists, err := resolveConfined(hostWorkDir, filepath.Join(resolvedDir, devcontainerFile), DevcontainerRelPath)
	if err != nil || !exists {
		return false, err
	}
	if !fileInfo.Mode().IsRegular() {
		return false, fmt.Errorf("%w: %s must be a regular file", ErrInvalidRequest, DevcontainerRelPath)
	}
	return true, nil
}

func resolveConfined(hostWorkDir, targetPath, label string) (string, os.FileInfo, bool, error) {
	if _, err := os.Lstat(targetPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, false, nil
		}
		return "", nil, false, fmt.Errorf("%w: check %s: %v", ErrInvalidRequest, label, err)
	}
	resolved, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		return "", nil, false, fmt.Errorf("%w: resolve %s: %v", ErrInvalidRequest, label, err)
	}
	rel, err := filepath.Rel(hostWorkDir, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", nil, false, fmt.Errorf("%w: %s escapes repository root", ErrInvalidRequest, label)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, false, fmt.Errorf("%w: stat %s: %v", ErrInvalidRequest, label, err)
	}
	return resolved, info, true, nil
}

// StartDevcontainerSetup launches a writing session on the client's default base image with a fixed task to draft .devcontainer/devcontainer.json without committing or pushing.
func (m *Manager) StartDevcontainerSetup(ctx context.Context, clientID, repoRelPath string, opts ...DevcontainerSetupOption) (Session, error) {
	var cfg devcontainerSetupConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	id := strings.TrimSpace(clientID)
	if id == "" {
		return Session{}, fmt.Errorf("%w: client_id is required", ErrInvalidRequest)
	}
	rec, err := m.store.Get(id)
	if err != nil {
		return Session{}, err
	}
	if rec.Broken {
		return Session{}, fmt.Errorf("%w: client %q: %s", ErrClientBroken, rec.Profile.ID, rec.BrokenReason)
	}

	has, err := HasDevcontainer(rec.Profile.Root, repoRelPath)
	if err != nil {
		return Session{}, err
	}
	if has && !cfg.regenerate {
		return Session{}, fmt.Errorf("%w: %s already exists in %q", ErrDevcontainerExists, DevcontainerRelPath, repoRelPath)
	}

	harness := cmp.Or(clients.Harness(strings.TrimSpace(string(rec.Profile.DefaultHarness))), clients.HarnessClaude)
	cmd, env := devcontainerSetupCommandAndEnv(harness)
	return m.Start(ctx, StartRequest{
		ClientID:  rec.Profile.ID,
		Harness:   harness,
		TicketID:  devcontainerSetupTicketID,
		Image:     strings.TrimSpace(rec.Profile.DefaultBaseImage),
		WorkDir:   repoRelPath,
		ReadOnly:  false,
		Env:       env,
		Cmd:       cmd,
		Tty:       true,
		OpenStdin: true,
	})
}

func devcontainerSetupCommandAndEnv(harness clients.Harness) ([]string, map[string]string) {
	switch harness {
	case clients.HarnessAgy:
		return []string{"agy", DevcontainerSetupPrompt}, map[string]string{
			"DBUS_SESSION_BUS_ADDRESS": "",
		}
	default:
		return []string{"claude", DevcontainerSetupPrompt}, nil
	}
}
