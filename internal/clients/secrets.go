package clients

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"sync"
)

var (
	ErrSecretNotFound           = errors.New("secret not found")
	ErrSecretServiceUnavailable = errors.New("secret service unavailable")
	ErrInvalidSecret            = errors.New("invalid secret")
)

// SecretStore stores and retrieves per-client secret values in an OS-backed
// credential store, scoped by clientID and secret name.
type SecretStore interface {
	Set(ctx context.Context, clientID, name, value string) error
	Get(ctx context.Context, clientID, name string) (string, error)
	Delete(ctx context.Context, clientID, name string) error
	ListNames(ctx context.Context, clientID string) ([]string, error)
}

// CommandRunner executes OS secret-store CLI commands.
type CommandRunner interface {
	Run(ctx context.Context, stdin, name string, args ...string) (stdout, stderr string, exitCode int, err error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, stdin, name string, args ...string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	err := cmd.Run()
	if err == nil {
		return outBuf.String(), errBuf.String(), 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return outBuf.String(), errBuf.String(), ee.ExitCode(), err
	}
	return outBuf.String(), errBuf.String(), -1, err
}

type osSecretStore struct {
	mu     sync.Mutex
	goos   string
	runner CommandRunner
}

// NewSecretStore returns the OS-backed SecretStore for the current platform,
// failing closed if the OS secret service CLI is unavailable.
func NewSecretStore() (SecretStore, error) {
	return NewOSSecretStore(goruntime.GOOS, nil)
}

// NewOSSecretStore constructs an OS-backed SecretStore for targetOS ("darwin"
// or "linux") using runner (or exec.CommandContext when runner is nil).
func NewOSSecretStore(targetOS string, runner CommandRunner) (SecretStore, error) {
	bins := map[string]string{"darwin": "security", "linux": "secret-tool"}
	bin, ok := bins[targetOS]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported platform %q", ErrSecretServiceUnavailable, targetOS)
	}
	if runner == nil {
		if _, err := exec.LookPath(bin); err != nil {
			return nil, fmt.Errorf("%w: %s not found: %v", ErrSecretServiceUnavailable, bin, err)
		}
		runner = execRunner{}
	}
	return &osSecretStore{goos: targetOS, runner: runner}, nil
}

// ResolveSecrets resolves all named secrets for clientID from store into a
// fresh env-var map, failing closed if store is nil or any secret is missing.
func ResolveSecrets(ctx context.Context, store SecretStore, clientID string, names []string) (map[string]string, error) {
	if !idRe.MatchString(clientID) {
		return nil, fmt.Errorf("%w: invalid client id %q", ErrInvalidSecret, clientID)
	}
	if len(names) == 0 {
		return nil, nil
	}
	if store == nil {
		return nil, fmt.Errorf("%w: secret store is nil", ErrSecretServiceUnavailable)
	}
	resolved := make(map[string]string, len(names))
	for _, name := range names {
		if !secretRe.MatchString(name) {
			return nil, fmt.Errorf("%w: invalid secret name %q", ErrInvalidSecret, name)
		}
		val, err := store.Get(ctx, clientID, name)
		if err != nil {
			return nil, fmt.Errorf("resolve secret %q for client %q: %w", name, clientID, err)
		}
		resolved[name] = val
	}
	return resolved, nil
}

func (s *osSecretStore) Set(ctx context.Context, clientID, name, value string) error {
	if err := validateSecretParams(clientID, name); err != nil {
		return err
	}
	if value == "" {
		return fmt.Errorf("%w: secret value must not be empty", ErrInvalidSecret)
	}
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("%w: secret value must not contain NUL bytes", ErrInvalidSecret)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.goos == "darwin" {
		stdinCmd := fmt.Sprintf("add-generic-password -U -s %s -a %s -X %s\n",
			secretScope(clientID, name), name, hex.EncodeToString([]byte(value)),
		)
		if _, stderr, code, err := s.runner.Run(ctx, stdinCmd, "security", "-i"); err != nil {
			return classifyErr("darwin", "set", code, stderr, err)
		}
		return s.darwinUpdateIndexLocked(ctx, clientID, name, true)
	}
	_, stderr, code, err := s.runner.Run(ctx, value, "secret-tool",
		"store", "--label="+secretScope(clientID, name),
		"app", "acf-factory", "scope", secretScope(clientID, name), "client", clientID, "name", name,
	)
	if err != nil {
		return classifyErr("linux", "store", code, stderr, err)
	}
	return nil
}

func (s *osSecretStore) Get(ctx context.Context, clientID, name string) (string, error) {
	if err := validateSecretParams(clientID, name); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getLocked(ctx, clientID, name)
}

func (s *osSecretStore) getLocked(ctx context.Context, clientID, name string) (string, error) {
	if s.goos == "darwin" {
		stdout, stderr, code, err := s.runner.Run(ctx, "", "security",
			"find-generic-password", "-s", secretScope(clientID, name), "-a", name, "-w",
		)
		if err != nil {
			return "", classifyErr("darwin", "get", code, stderr, err)
		}
		return strings.TrimSuffix(stdout, "\n"), nil
	}
	stdout, stderr, code, err := s.runner.Run(ctx, "", "secret-tool", "lookup", "scope", secretScope(clientID, name))
	if err != nil {
		return "", classifyErr("linux", "lookup", code, stderr, err)
	}
	return strings.TrimSuffix(stdout, "\n"), nil
}

func (s *osSecretStore) Delete(ctx context.Context, clientID, name string) error {
	if err := validateSecretParams(clientID, name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.goos == "darwin" {
		if _, stderr, code, err := s.runner.Run(ctx, "", "security",
			"delete-generic-password", "-s", secretScope(clientID, name), "-a", name,
		); err != nil {
			return classifyErr("darwin", "delete", code, stderr, err)
		}
		return s.darwinUpdateIndexLocked(ctx, clientID, name, false)
	}
	if _, err := s.getLocked(ctx, clientID, name); err != nil {
		return err
	}
	if _, stderr, code, err := s.runner.Run(ctx, "", "secret-tool", "clear", "scope", secretScope(clientID, name)); err != nil {
		return classifyErr("linux", "clear", code, stderr, err)
	}
	return nil
}

func (s *osSecretStore) ListNames(ctx context.Context, clientID string) ([]string, error) {
	if !idRe.MatchString(clientID) {
		return nil, fmt.Errorf("%w: invalid client id %q", ErrInvalidSecret, clientID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.goos == "darwin" {
		return s.darwinReadIndexLocked(ctx, clientID)
	}
	stdout, stderr, code, err := s.runner.Run(ctx, "", "secret-tool", "search", "--all", "app", "acf-factory", "client", clientID)
	if err != nil {
		if code == 1 && strings.TrimSpace(stderr) == "" {
			return nil, nil
		}
		return nil, classifyErr("linux", "search", code, stderr, err)
	}
	var names []string
	for _, out := range []string{stdout, stderr} {
		for _, line := range strings.Split(out, "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && strings.TrimSpace(k) == "attribute.name" {
				if n := strings.TrimSpace(v); secretRe.MatchString(n) {
					names = append(names, n)
				}
			}
		}
	}
	sort.Strings(names)
	return slices.Compact(names), nil
}

func (s *osSecretStore) darwinReadIndexLocked(ctx context.Context, clientID string) ([]string, error) {
	stdout, stderr, code, err := s.runner.Run(ctx, "", "security",
		"find-generic-password", "-s", "acf-factory/"+clientID, "-a", clientID, "-w",
	)
	if err != nil {
		if isDarwinNotFound(code, stderr) {
			return nil, nil
		}
		return nil, classifyErr("darwin", "list", code, stderr, err)
	}
	var names []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &names); err != nil {
		return nil, fmt.Errorf("%w: corrupt secret index: %v", ErrSecretServiceUnavailable, err)
	}
	sort.Strings(names)
	return slices.Compact(names), nil
}

func (s *osSecretStore) darwinUpdateIndexLocked(ctx context.Context, clientID, name string, add bool) error {
	names, err := s.darwinReadIndexLocked(ctx, clientID)
	if err != nil {
		return err
	}
	if add && !slices.Contains(names, name) {
		names = append(names, name)
	} else if !add {
		names = slices.DeleteFunc(names, func(n string) bool { return n == name })
	}
	if len(names) == 0 {
		_, stderr, code, err := s.runner.Run(ctx, "", "security",
			"delete-generic-password", "-s", "acf-factory/"+clientID, "-a", clientID,
		)
		if err != nil && !isDarwinNotFound(code, stderr) {
			return classifyErr("darwin", "delete-index", code, stderr, err)
		}
		return nil
	}
	sort.Strings(names)
	raw, err := json.Marshal(slices.Compact(names))
	if err != nil {
		return err
	}
	stdinCmd := fmt.Sprintf("add-generic-password -U -s %s -a %s -X %s\n",
		"acf-factory/"+clientID, clientID, hex.EncodeToString(raw),
	)
	_, stderr, code, err := s.runner.Run(ctx, stdinCmd, "security", "-i")
	if err != nil {
		return classifyErr("darwin", "update-index", code, stderr, err)
	}
	return nil
}

func secretScope(clientID, name string) string { return "acf-factory/" + clientID + "/" + name }

func validateSecretParams(clientID, name string) error {
	if !idRe.MatchString(clientID) {
		return fmt.Errorf("%w: invalid client id %q", ErrInvalidSecret, clientID)
	}
	if !secretRe.MatchString(name) {
		return fmt.Errorf("%w: invalid secret name %q", ErrInvalidSecret, name)
	}
	return nil
}

func isDarwinNotFound(code int, stderr string) bool {
	return code == 44 || strings.Contains(stderr, "could not be found in the keychain")
}

func classifyErr(goos, op string, code int, stderr string, err error) error {
	if goos == "darwin" && isDarwinNotFound(code, stderr) && (op == "get" || op == "delete") {
		return ErrSecretNotFound
	}
	if goos == "linux" && op == "lookup" && code == 1 && strings.TrimSpace(stderr) == "" {
		return ErrSecretNotFound
	}
	return fmt.Errorf("%w: %s %s failed (exit %d)", ErrSecretServiceUnavailable, goos, op, code)
}
