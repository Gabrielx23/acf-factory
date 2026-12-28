package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/egress"
)

func TestCLIVersionAndCtlRoundTrip(t *testing.T) {
	var out, errBuf bytes.Buffer
	if err := run(context.Background(), []string{"-version"}, func(string) string { return "" }, &out, &errBuf); err != nil {
		t.Fatalf("run -version: %v", err)
	}
	if !strings.Contains(out.String(), "factory-egress") {
		t.Fatalf("unexpected version output: %q", out.String())
	}

	sockDir, err := os.MkdirTemp("/tmp", "acf-egcli-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "c.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"-control-sock", sock, "-bind-host", "127.0.0.1"}, func(string) string { return "" }, ioDiscard{}, ioDiscard{})
	}()

	// Wait briefly for socket startup.
	var healthOut bytes.Buffer
	ready := false
	for i := 0; i < 40; i++ {
		healthOut.Reset()
		if err := run(context.Background(), []string{"ctl", "-sock", sock, "health"}, func(string) string { return "" }, &healthOut, &errBuf); err == nil {
			ready = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		cancel()
		t.Fatalf("control socket did not become ready")
	}

	var setOut bytes.Buffer
	if err := run(context.Background(), []string{"ctl", "-sock", sock, "set-client", "cli-a", "api.anthropic.com:443"}, func(string) string { return "" }, &setOut, &errBuf); err != nil {
		cancel()
		t.Fatalf("ctl set-client: %v", err)
	}
	var ep egress.ClientEndpoint
	if err := json.Unmarshal(setOut.Bytes(), &ep); err != nil || ep.ClientID != "cli-a" || ep.ListenAddr == "" {
		cancel()
		t.Fatalf("unexpected set-client output: %q err=%v", setOut.String(), err)
	}

	var listOut bytes.Buffer
	if err := run(context.Background(), []string{"ctl", "-sock", sock, "clients"}, func(string) string { return "" }, &listOut, &errBuf); err != nil {
		cancel()
		t.Fatalf("ctl clients: %v", err)
	}
	if !strings.Contains(listOut.String(), `"cli-a"`) {
		cancel()
		t.Fatalf("expected cli-a in clients output: %s", listOut.String())
	}

	if err := run(context.Background(), []string{"ctl", "-sock", sock, "remove-client", "cli-a"}, func(string) string { return "" }, &bytes.Buffer{}, &errBuf); err != nil {
		cancel()
		t.Fatalf("ctl remove-client: %v", err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("daemon shutdown error: %v", err)
	}
}

func TestCLIBindHostFailClosed(t *testing.T) {
	var out, errBuf bytes.Buffer
	for _, bad := range []string{"0.0.0.0", "::", "localhost"} {
		if err := run(context.Background(), []string{"-bind-host", bad}, func(string) string { return "" }, &out, &errBuf); err == nil {
			t.Errorf("expected -bind-host %q to fail closed", bad)
		}
	}

	sockDir, err := os.MkdirTemp("/tmp", "acf-egfc-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "c.sock")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"-control-sock", sock}, func(string) string { return "" }, ioDiscard{}, ioDiscard{})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("daemon shutdown error: %v", err)
		}
	}()

	ready := false
	for i := 0; i < 40; i++ {
		if err := run(context.Background(), []string{"ctl", "-sock", sock, "health"}, func(string) string { return "" }, &bytes.Buffer{}, &errBuf); err == nil {
			ready = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("control socket did not become ready")
	}

	// Omitting listen-addr without -bind-host must fail closed.
	if err := run(context.Background(), []string{"ctl", "-sock", sock, "set-client", "cli-a", "api.anthropic.com:443"}, func(string) string { return "" }, &bytes.Buffer{}, &errBuf); err == nil {
		t.Fatalf("expected set-client without listen-addr or bind-host to fail closed")
	}

	// Explicit non-wildcard listen-addr succeeds.
	var setOut bytes.Buffer
	if err := run(context.Background(), []string{"ctl", "-sock", sock, "set-client", "cli-a", "api.anthropic.com:443", "127.0.0.1:0"}, func(string) string { return "" }, &setOut, &errBuf); err != nil {
		t.Fatalf("expected explicit listen-addr to succeed: %v", err)
	}
}

func TestCLIHostTargetFailClosedAndSetClientHostPorts(t *testing.T) {
	var out, errBuf bytes.Buffer
	for _, bad := range []string{"0.0.0.0", "::", "fe80::1%eth0", "host.docker.internal:5432", "bad/host", "bad host"} {
		if err := run(context.Background(), []string{"-host-target", bad}, func(string) string { return "" }, &out, &errBuf); err == nil {
			t.Errorf("expected -host-target %q to fail closed", bad)
		}
	}

	sockDir, err := os.MkdirTemp("/tmp", "acf-eght-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "c.sock")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"-control-sock", sock, "-bind-host", "127.0.0.1", "-host-target", "127.0.0.1"}, func(string) string { return "" }, ioDiscard{}, ioDiscard{})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("daemon shutdown error: %v", err)
		}
	}()

	ready := false
	for i := 0; i < 40; i++ {
		if err := run(context.Background(), []string{"ctl", "-sock", sock, "health"}, func(string) string { return "" }, &bytes.Buffer{}, &errBuf); err == nil {
			ready = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("control socket did not become ready")
	}

	var setOut bytes.Buffer
	if err := run(context.Background(), []string{"ctl", "-sock", sock, "set-client", "-host-ports", "5432,6379", "cli-hp", "db.example.com:443"}, func(string) string { return "" }, &setOut, &errBuf); err != nil {
		t.Fatalf("ctl set-client -host-ports: %v", err)
	}
	var ep egress.ClientEndpoint
	if err := json.Unmarshal(setOut.Bytes(), &ep); err != nil || ep.ClientID != "cli-hp" || len(ep.HostPorts) != 2 || ep.HostPorts[0] != 5432 || ep.HostPorts[1] != 6379 {
		t.Fatalf("unexpected set-client -host-ports output: %q err=%v", setOut.String(), err)
	}
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }
