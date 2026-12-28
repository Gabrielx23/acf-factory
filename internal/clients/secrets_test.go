package clients

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type fakeSecretRunner struct {
	failWith      string
	linuxStderrOK bool
	darwin        map[string]string            // service -> password
	linux         map[string]map[string]string // scope -> attrs+value
}

func newFakeSecretRunner() *fakeSecretRunner {
	return &fakeSecretRunner{
		darwin: make(map[string]string),
		linux:  make(map[string]map[string]string),
	}
}

func (f *fakeSecretRunner) Run(_ context.Context, stdin, bin string, args ...string) (string, string, int, error) {
	if f.failWith != "" {
		return "", f.failWith, 1, errors.New(f.failWith)
	}
	switch bin {
	case "security":
		return f.runDarwin(stdin, args)
	case "secret-tool":
		return f.runLinux(stdin, args)
	default:
		return "", "unknown binary", -1, errors.New("not found")
	}
}

func (f *fakeSecretRunner) runDarwin(stdin string, args []string) (string, string, int, error) {
	if len(args) == 0 {
		return "", "missing subcommand", 2, errors.New("exit 2")
	}
	if args[0] == "-i" {
		fields := strings.Fields(strings.TrimSpace(stdin))
		if len(fields) == 0 || fields[0] != "add-generic-password" {
			return "", "bad interactive command", 2, errors.New("exit 2")
		}
		svc := flagVal(fields[1:], "-s")
		if flagVal(fields[1:], "-w") != "" {
			return "", "must not use -w", 2, errors.New("exit 2")
		}
		hexVal := flagVal(fields[1:], "-X")
		raw, err := hex.DecodeString(hexVal)
		if err != nil {
			return "", "bad hex", 2, err
		}
		f.darwin[svc] = string(raw)
		return "", "", 0, nil
	}
	svc := flagVal(args, "-s")
	switch args[0] {
	case "add-generic-password":
		return "", "argv -w exposure forbidden", 2, errors.New("exit 2")
	case "find-generic-password":
		v, ok := f.darwin[svc]
		if !ok {
			return "", "SecKeychainSearchCopyNext: The specified item could not be found in the keychain.", 44, errors.New("exit 44")
		}
		return v + "\n", "", 0, nil
	case "delete-generic-password":
		if _, ok := f.darwin[svc]; !ok {
			return "", "The specified item could not be found in the keychain.", 44, errors.New("exit 44")
		}
		delete(f.darwin, svc)
		return "", "", 0, nil
	default:
		return "", "unsupported", 2, errors.New("exit 2")
	}
}

func (f *fakeSecretRunner) runLinux(stdin string, args []string) (string, string, int, error) {
	if len(args) == 0 {
		return "", "missing subcommand", 2, errors.New("exit 2")
	}
	switch args[0] {
	case "store":
		attrs := parseAttrs(args[2:])
		attrs["__val"] = stdin
		f.linux[attrs["scope"]] = attrs
		return "", "", 0, nil
	case "lookup":
		attrs := parseAttrs(args[1:])
		item, ok := f.linux[attrs["scope"]]
		if !ok {
			return "", "", 1, errors.New("exit 1")
		}
		return item["__val"], "", 0, nil
	case "clear":
		attrs := parseAttrs(args[1:])
		delete(f.linux, attrs["scope"])
		return "", "", 0, nil
	case "search":
		attrs := parseAttrs(args[2:])
		var out strings.Builder
		found := false
		for _, item := range f.linux {
			if item["app"] == attrs["app"] && item["client"] == attrs["client"] {
				found = true
				fmt.Fprintf(&out, "[/org/freedesktop/secrets/item/%s]\nattribute.name = %s\n", item["name"], item["name"])
			}
		}
		if !found {
			return "", "", 1, errors.New("exit 1")
		}
		if f.linuxStderrOK {
			return "", out.String(), 0, nil
		}
		return out.String(), "", 0, nil
	default:
		return "", "unsupported", 2, errors.New("exit 2")
	}
}

func flagVal(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func parseAttrs(args []string) map[string]string {
	m := make(map[string]string)
	for i := 0; i+1 < len(args); i += 2 {
		m[args[i]] = args[i+1]
	}
	return m
}

func TestOSSecretStoreLifecycleAndIsolation(t *testing.T) {
	ctx := context.Background()
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			runner := newFakeSecretRunner()
			st, err := NewOSSecretStore(goos, runner)
			if err != nil {
				t.Fatalf("NewOSSecretStore(%s): %v", goos, err)
			}

			if err := st.Set(ctx, "client-a", "API_KEY", "secret-a-1"); err != nil {
				t.Fatalf("Set client-a API_KEY: %v", err)
			}
			if err := st.Set(ctx, "client-a", "DB_PASS", "secret-a-2"); err != nil {
				t.Fatalf("Set client-a DB_PASS: %v", err)
			}
			if err := st.Set(ctx, "client-b", "API_KEY", "secret-b-1"); err != nil {
				t.Fatalf("Set client-b API_KEY: %v", err)
			}

			gotA, err := st.Get(ctx, "client-a", "API_KEY")
			if err != nil || gotA != "secret-a-1" {
				t.Fatalf("Get client-a API_KEY = %q, %v", gotA, err)
			}
			gotB, err := st.Get(ctx, "client-b", "API_KEY")
			if err != nil || gotB != "secret-b-1" {
				t.Fatalf("Get client-b API_KEY = %q, %v", gotB, err)
			}

			namesA, err := st.ListNames(ctx, "client-a")
			if err != nil || !slices.Equal(namesA, []string{"API_KEY", "DB_PASS"}) {
				t.Fatalf("ListNames client-a = %v, %v", namesA, err)
			}
			namesB, err := st.ListNames(ctx, "client-b")
			if err != nil || !slices.Equal(namesB, []string{"API_KEY"}) {
				t.Fatalf("ListNames client-b = %v, %v", namesB, err)
			}

			if err := st.Delete(ctx, "client-a", "API_KEY"); err != nil {
				t.Fatalf("Delete client-a API_KEY: %v", err)
			}
			if _, err := st.Get(ctx, "client-a", "API_KEY"); !errors.Is(err, ErrSecretNotFound) {
				t.Fatalf("Get deleted secret = %v, want ErrSecretNotFound", err)
			}
			if err := st.Delete(ctx, "client-a", "API_KEY"); !errors.Is(err, ErrSecretNotFound) {
				t.Fatalf("Delete missing secret = %v, want ErrSecretNotFound", err)
			}
			// Client B remains intact.
			if gotB, err := st.Get(ctx, "client-b", "API_KEY"); err != nil || gotB != "secret-b-1" {
				t.Fatalf("client-b affected by client-a delete: %q, %v", gotB, err)
			}

			// Delete last remaining secret for client-a and verify ListNames is empty.
			if err := st.Delete(ctx, "client-a", "DB_PASS"); err != nil {
				t.Fatalf("Delete last secret DB_PASS: %v", err)
			}
			if namesAfter, err := st.ListNames(ctx, "client-a"); err != nil || len(namesAfter) != 0 {
				t.Fatalf("ListNames after deleting last secret = %v, %v", namesAfter, err)
			}
		})
	}

	// Verify Linux ListNames also parses attribute.name lines from stderr.
	linuxRunner := newFakeSecretRunner()
	linuxRunner.linuxStderrOK = true
	stLinux, err := NewOSSecretStore("linux", linuxRunner)
	if err != nil {
		t.Fatal(err)
	}
	if err := stLinux.Set(ctx, "client-a", "STDERR_KEY", "val"); err != nil {
		t.Fatal(err)
	}
	if names, err := stLinux.ListNames(ctx, "client-a"); err != nil || !slices.Equal(names, []string{"STDERR_KEY"}) {
		t.Fatalf("ListNames from linux stderr = %v, %v", names, err)
	}
}

func TestOSSecretStoreFailClosedAndValidation(t *testing.T) {
	ctx := context.Background()
	if _, err := NewOSSecretStore("windows", newFakeSecretRunner()); !errors.Is(err, ErrSecretServiceUnavailable) {
		t.Fatalf("unsupported OS = %v, want ErrSecretServiceUnavailable", err)
	}

	runner := newFakeSecretRunner()
	runner.failWith = "dbus-daemon: org.freedesktop.secrets unavailable secret = super-secret-leak"
	st, err := NewOSSecretStore("linux", runner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Get(ctx, "client-a", "API_KEY"); !errors.Is(err, ErrSecretServiceUnavailable) || strings.Contains(err.Error(), "super-secret-leak") {
		t.Fatalf("unavailable service Get = %v", err)
	}
	if err := st.Set(ctx, "client-a", "API_KEY", "val"); !errors.Is(err, ErrSecretServiceUnavailable) || strings.Contains(err.Error(), "super-secret-leak") {
		t.Fatalf("unavailable service Set = %v", err)
	}
	if err := st.Delete(ctx, "client-a", "API_KEY"); !errors.Is(err, ErrSecretServiceUnavailable) || strings.Contains(err.Error(), "super-secret-leak") {
		t.Fatalf("unavailable service Delete = %v", err)
	}
	if _, err := st.ListNames(ctx, "client-a"); !errors.Is(err, ErrSecretServiceUnavailable) || strings.Contains(err.Error(), "super-secret-leak") {
		t.Fatalf("unavailable service ListNames = %v", err)
	}

	if err := st.Set(ctx, "../bad", "API_KEY", "val"); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("invalid clientID = %v, want ErrInvalidSecret", err)
	}
	if _, err := st.ListNames(ctx, "../bad"); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("ListNames invalid clientID = %v, want ErrInvalidSecret", err)
	}
	if err := st.Set(ctx, "client-a", "BAD-NAME", "val"); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("invalid secret name = %v, want ErrInvalidSecret", err)
	}
	if err := st.Set(ctx, "client-a", "API_KEY", "a\x00b"); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("NUL byte in value = %v, want ErrInvalidSecret", err)
	}
	for _, goos := range []string{"darwin", "linux"} {
		osStore, err := NewOSSecretStore(goos, newFakeSecretRunner())
		if err != nil {
			t.Fatal(err)
		}
		if err := osStore.Set(ctx, "client-a", "API_KEY", ""); !errors.Is(err, ErrInvalidSecret) {
			t.Fatalf("%s empty secret value = %v, want ErrInvalidSecret", goos, err)
		}
	}

	if _, err := ResolveSecrets(ctx, nil, "client-a", []string{"API_KEY"}); !errors.Is(err, ErrSecretServiceUnavailable) {
		t.Fatalf("ResolveSecrets nil store = %v, want ErrSecretServiceUnavailable", err)
	}
}

func TestResolveSecrets(t *testing.T) {
	ctx := context.Background()
	st, err := NewOSSecretStore("darwin", newFakeSecretRunner())
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Set(ctx, "client-a", "TOKEN_A", "val-a")
	_ = st.Set(ctx, "client-a", "TOKEN_B", "val-b")

	env, err := ResolveSecrets(ctx, st, "client-a", []string{"TOKEN_A", "TOKEN_B"})
	if err != nil {
		t.Fatalf("ResolveSecrets: %v", err)
	}
	if env["TOKEN_A"] != "val-a" || env["TOKEN_B"] != "val-b" {
		t.Fatalf("unexpected resolved env: %v", env)
	}
	if _, err := ResolveSecrets(ctx, st, "client-a", []string{"MISSING"}); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("missing secret = %v, want ErrSecretNotFound", err)
	}
	if env, err := ResolveSecrets(ctx, nil, "client-a", nil); err != nil || env != nil {
		t.Fatalf("empty names with nil store = %v, %v, want nil, nil", env, err)
	}
	if _, err := ResolveSecrets(ctx, st, "client-a", []string{"BAD-NAME"}); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("invalid secret name = %v, want ErrInvalidSecret", err)
	}
}
