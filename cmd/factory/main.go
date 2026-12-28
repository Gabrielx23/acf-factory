package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/acf"
	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
	"github.com/Gabrielx23/acf-factory/internal/terminals"
	"github.com/Gabrielx23/acf-factory/ui"
)

const (
	defaultAddr    = "127.0.0.1:7337"
	dataDirEnv     = "ACF_FACTORY_DATA_DIR"
	authTokenFile  = "auth.token"
	authCookieName = "acf_factory_token"
	tokenBytes     = 32
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	execPath, execErr := os.Executable()
	if err := run(ctx, os.Args[1:], os.Getenv(dataDirEnv), execPath, execErr, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(os.Stderr, "factory: %v\n", err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, envDataDir, execPath string, execErr error, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "serve" {
		fmt.Fprintln(stderr, "usage: factory serve [--addr 127.0.0.1:7337] [--data-dir PATH] [--container-bridge-bind] [--no-open]")
		return errors.New("unknown or missing subcommand")
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", defaultAddr, "loopback listen address (127.0.0.1:<port> or [::1]:<port>)")
	dataDirFlag := fs.String("data-dir", "", "factory data directory (default <executable-dir>/data)")
	bridgeBind := fs.Bool("container-bridge-bind", false, "bind socket on 0.0.0.0 inside container while preserving loopback Host/Origin checks")
	noOpen := fs.Bool("no-open", false, "do not automatically open the startup URL in a browser")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if strings.TrimSpace(*dataDirFlag) == "" && strings.TrimSpace(envDataDir) == "" && execErr != nil {
		return fmt.Errorf("locate executable for default data directory: %w", execErr)
	}
	dataDir, err := resolveDataDir(*dataDirFlag, envDataDir, execPath)
	if err != nil {
		return err
	}
	autoOpen := shouldAutoOpenBrowser(*noOpen, *bridgeBind, os.Getenv("ACF_FACTORY_NO_OPEN"))
	return serveWithOptions(ctx, *addr, dataDir, *bridgeBind, autoOpen, stdout, stderr)
}

func validateLoopbackAddr(addr string) (network, canonical string, err error) {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return "", "", fmt.Errorf("invalid listen address %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", "", fmt.Errorf("invalid port in listen address %q", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" || (ip != netip.AddrFrom4([4]byte{127, 0, 0, 1}) && ip != netip.IPv6Loopback()) {
		return "", "", fmt.Errorf("refusing non-loopback listen address %q: only 127.0.0.1 or ::1 is permitted", addr)
	}
	if ip.Is6() {
		return "tcp6", net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
	}
	return "tcp4", net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
}

func resolveListenAddr(canonical string, bridgeBind bool) (network, listenAddr string, err error) {
	network, canonical, err = validateLoopbackAddr(canonical)
	if err != nil {
		return "", "", err
	}
	if !bridgeBind {
		return network, canonical, nil
	}
	_, portStr, err := net.SplitHostPort(canonical)
	if err != nil {
		return "", "", err
	}
	return "tcp4", "0.0.0.0:" + portStr, nil
}

func resolveDataDir(flagVal, envVal, execPath string) (string, error) {
	for _, v := range []string{flagVal, envVal} {
		if v = strings.TrimSpace(v); v != "" {
			return filepath.Clean(v), nil
		}
	}
	if strings.TrimSpace(execPath) == "" {
		return "", errors.New("cannot resolve default data directory: executable path is empty")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(execPath), "data")), nil
}

func ensureAuthToken(dataDir string) (string, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", fmt.Errorf("create data directory %q: %w", dataDir, err)
	}
	if err := os.Chmod(dataDir, 0o700); err != nil {
		return "", fmt.Errorf("chmod data directory %q: %w", dataDir, err)
	}
	tokenPath := filepath.Join(dataDir, authTokenFile)
	if tok, err := readTokenFile(tokenPath); err == nil || !errors.Is(err, os.ErrNotExist) {
		return tok, err
	}
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate auth token: %w", err)
	}
	tok := hex.EncodeToString(raw)
	f, err := os.OpenFile(tokenPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return readTokenFile(tokenPath)
		}
		return "", fmt.Errorf("create auth token file: %w", err)
	}
	_, wErr := f.WriteString(tok + "\n")
	if err := errors.Join(wErr, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(tokenPath)
		return "", fmt.Errorf("write auth token file: %w", err)
	}
	return tok, nil
}

func readTokenFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("auth token %q must be a regular file with mode 0600", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read auth token: %w", err)
	}
	if tok := strings.TrimSpace(string(b)); len(tok) >= tokenBytes {
		return tok, nil
	}
	return "", fmt.Errorf("auth token %q is empty or too short", path)
}

func newFactoryHandler(boundAddr, token string, discoverEngine func(context.Context) (runtime.EngineInfo, error), auditStore *audit.Store) http.Handler {
	return newFactoryHandlerWithDeps(boundAddr, token, FactoryDeps{
		DiscoverEngine: discoverEngine,
		AuditStore:     auditStore,
	})
}

func newFactoryHandlerWithDeps(boundAddr, token string, deps FactoryDeps) http.Handler {
	deps.BoundAddr = boundAddr
	deps.AuthToken = token
	origin := "http://" + boundAddr
	mux := http.NewServeMux()
	registerAPIRoutes(mux, deps)
	mux.Handle("/", ui.Handler())

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		isAPI := strings.HasPrefix(r.URL.Path, "/api/")
		logReject := func(code int, reason string) {
			if deps.Logf == nil || !isAPI {
				return
			}
			_, cookieErr := r.Cookie(authCookieName)
			deps.Logf("http %d %s method=%s path=%s host=%q origins=%q authHeaders=%d hasCookie=%t upgrade=%q",
				code, reason, r.Method, r.URL.Path, r.Host, r.Header.Values("Origin"),
				len(r.Header.Values("Authorization")), cookieErr == nil, r.Header.Get("Upgrade"))
		}
		if r.Host != boundAddr {
			logReject(http.StatusForbidden, "host mismatch")
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if origins := r.Header.Values("Origin"); len(origins) > 1 || (len(origins) == 1 && origins[0] != origin) {
			logReject(http.StatusForbidden, "origin mismatch")
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.URL.Query().Has("token") {
			if vals := r.URL.Query()["token"]; len(vals) != 1 || !tokensEqual(vals[0], token) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name: authCookieName, Value: token, Path: "/",
				HttpOnly: true, SameSite: http.SameSiteStrictMode,
			})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		if !isAuthenticated(r, token) {
			logReject(http.StatusUnauthorized, "unauthorized")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func isAuthenticated(r *http.Request, token string) bool {
	if auths := r.Header.Values("Authorization"); len(auths) > 1 {
		return false
	} else if len(auths) == 1 {
		scheme, tok, ok := strings.Cut(auths[0], " ")
		return ok && strings.EqualFold(scheme, "Bearer") && tokensEqual(tok, token)
	}
	c, err := r.Cookie(authCookieName)
	return err == nil && tokensEqual(c.Value, token)
}

func tokensEqual(got, want string) bool {
	return len(got) > 0 && len(want) > 0 && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

type composeBrokerAdapter struct {
	rt *runtime.EngineClient
}

func (a composeBrokerAdapter) RunComposeAction(ctx context.Context, spec gitbroker.SessionSpec, action, service, repoDir string) (gitbroker.Response, error) {
	switch action {
	case "restart":
		info, err := a.rt.RestartComposeService(ctx, spec.ClientID, spec.SessionID, service)
		if err != nil {
			return gitbroker.Response{ExitCode: 1, Error: err.Error()}, err
		}
		return gitbroker.Response{ExitCode: 0, Stdout: fmt.Sprintf("restarted %s (%s)\n", info.ServiceName, info.Status)}, nil
	case "rebuild":
		info, err := a.rt.RebuildComposeService(ctx, runtime.ComposeStackSpec{
			ClientID:   spec.ClientID,
			SessionID:  spec.SessionID,
			ClientRoot: spec.ClientRoot,
			RepoDir:    repoDir,
		}, service)
		if err != nil {
			return gitbroker.Response{ExitCode: 1, Error: err.Error()}, err
		}
		return gitbroker.Response{ExitCode: 0, Stdout: fmt.Sprintf("rebuilt %s (%s)\n", info.ServiceName, info.Status)}, nil
	default:
		return gitbroker.Response{ExitCode: 1, Error: "unsupported compose action"}, fmt.Errorf("unsupported compose action %q", action)
	}
}

var openBrowserFunc = openBrowserURL

func shouldAutoOpenBrowser(noOpenFlag, bridgeBind bool, envNoOpen string) bool {
	if noOpenFlag || bridgeBind {
		return false
	}
	trimmed := strings.TrimSpace(envNoOpen)
	return trimmed != "1" && !strings.EqualFold(trimmed, "true")
}

func openBrowserURL(targetURL string) error {
	var cmd *exec.Cmd
	switch goruntime.GOOS {
	case "darwin":
		cmd = exec.Command("/usr/bin/open", targetURL)
	case "linux":
		bin, err := exec.LookPath("xdg-open")
		if err != nil {
			return err
		}
		cmd = exec.Command(bin, targetURL)
	default:
		return fmt.Errorf("auto-open browser unsupported on %s", goruntime.GOOS)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func serve(ctx context.Context, addr, dataDir string, stdout io.Writer) error {
	return serveWithOptions(ctx, addr, dataDir, false, false, stdout, io.Discard)
}

func shouldEnableBrokerLoopbackTCP(goos string, kind runtime.EngineKind) bool {
	return goos == "darwin" && kind == runtime.EngineDockerDesktop
}

func serveWithOptions(ctx context.Context, addr, dataDir string, bridgeBind, autoOpen bool, stdout, stderr io.Writer) error {
	_, canonical, err := validateLoopbackAddr(addr)
	if err != nil {
		return err
	}
	listenNet, listenAddr, err := resolveListenAddr(canonical, bridgeBind)
	if err != nil {
		return err
	}
	token, err := ensureAuthToken(dataDir)
	if err != nil {
		return err
	}
	auditStore, err := audit.Open(dataDir)
	if err != nil {
		return fmt.Errorf("open audit store: %w", err)
	}
	defer func() { _ = auditStore.Close() }()
	homeDir, _ := os.UserHomeDir()
	clientStore, err := clients.NewStore(clients.StoreOptions{DataDir: dataDir, HomeDir: homeDir})
	if err != nil {
		return fmt.Errorf("open client store: %w", err)
	}
	snapshotMgr, err := sessions.NewSnapshotManager(dataDir, clientStore, auditStore)
	if err != nil {
		return fmt.Errorf("open snapshot store: %w", err)
	}
	defer func() { _ = snapshotMgr.Close() }()
	acfService, err := acf.NewService(acf.Options{
		DataDir: dataDir,
		Clients: clientStore,
		Audit:   auditStore,
	})
	if err != nil {
		return fmt.Errorf("open acf service: %w", err)
	}
	defer func() { _ = acfService.Close() }()
	secretStore, secErr := clients.NewSecretStore()
	if secErr != nil && stderr != nil {
		fmt.Fprintf(stderr, "factory: warning: OS secret store unavailable (%v); clients declaring secrets will fail closed\n", secErr)
	}
	var logMu sync.Mutex
	var logf func(format string, args ...any)
	if stderr != nil {
		logf = func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			fmt.Fprintf(stderr, "factory: "+format+"\n", args...)
		}
	}
	discoverEngine := func(ctx context.Context) (runtime.EngineInfo, error) {
		return runtime.DiscoverEngine(ctx, runtime.DiscoverOptions{})
	}
	var (
		sessionMgr    *sessions.Manager
		terminalMgr   *terminals.Manager
		composeRunner gitbroker.ComposeActionRunner
		blockedEvents func(context.Context) ([]egress.BlockedEvent, error)
		rtClient      *runtime.EngineClient
		engineKind    runtime.EngineKind
	)
	if info, err := discoverEngine(ctx); err == nil {
		engineKind = info.Kind
		if rc, rtErr := runtime.NewEngineClient(info); rtErr == nil {
			rtClient = rc
			composeRunner = composeBrokerAdapter{rt: rtClient}
			terminalMgr = terminals.NewManager(rtClient, terminals.Options{Logf: logf})
			defer func() { _ = terminalMgr.Close() }()
			blockedEvents = func(reqCtx context.Context) ([]egress.BlockedEvent, error) {
				raw, err := rtClient.EgressBlockedEvents(reqCtx, "", "")
				if err != nil {
					if errors.Is(err, runtime.ErrEgressProxyUnhealthy) {
						return []egress.BlockedEvent{}, nil
					}
					return nil, err
				}
				out := make([]egress.BlockedEvent, len(raw))
				for i, ev := range raw {
					out[i] = egress.BlockedEvent{
						Timestamp: ev.Timestamp,
						ClientID:  ev.ClientID,
						Target:    ev.Target,
						Reason:    ev.Reason,
					}
				}
				return out, nil
			}
		}
	}
	brokerDir := cmp.Or(strings.TrimSpace(os.Getenv("ACF_BROKER_SOCKET_DIR")), filepath.Join(dataDir, "broker"))
	enableLoopbackTCP := shouldEnableBrokerLoopbackTCP(goruntime.GOOS, engineKind)
	broker, err := gitbroker.New(brokerDir, gitbroker.Options{
		Audit:             auditStore,
		ComposeRunner:     composeRunner,
		PushGate:          acfService,
		EnableLoopbackTCP: enableLoopbackTCP,
		PrePushPipeline: func(reqCtx context.Context, spec gitbroker.SessionSpec, repoDir, commitSHA string) error {
			repoPath := "."
			if rel, rErr := filepath.Rel(spec.ClientRoot, repoDir); rErr == nil && !strings.HasPrefix(rel, "..") {
				repoPath = filepath.ToSlash(filepath.Clean(rel))
			}
			_, pErr := acfService.RunLocalPipeline(reqCtx, acf.PipelineRunRequest{
				ClientID:   spec.ClientID,
				ClientRoot: spec.ClientRoot,
				RepoPath:   repoPath,
				RefID:      commitSHA,
				SessionID:  spec.SessionID,
			})
			return pErr
		},
	})
	if err != nil {
		return fmt.Errorf("open git broker: %w", err)
	}
	defer func() { _ = broker.Close() }()
	if rtClient != nil {
		mgr, mgrErr := sessions.NewManager(clientStore, rtClient, sessions.Options{
			DataDir:   dataDir,
			Audit:     auditStore,
			Secrets:   secretStore,
			Broker:    broker,
			Terminals: terminalMgr,
			Snapshots: snapshotMgr,
			OnSharedAccountWarning: func(ctx context.Context, w sessions.SharedAccountWarning) {
				_, _ = auditStore.Append(ctx, audit.Event{
					Kind:     audit.KindSharedAccountWarn,
					ClientID: w.ClientID,
					Summary:  fmt.Sprintf("shared login volume %s (%s) with %s", w.LoginVolume, w.Harness, strings.Join(w.OtherClientIDs, ", ")),
					Details: map[string]any{
						"harness":          string(w.Harness),
						"login_volume":     w.LoginVolume,
						"other_client_ids": w.OtherClientIDs,
					},
				})
			},
		})
		if mgrErr == nil {
			sessionMgr = mgr
			acfService.SetRunner(mgr)
			recCtx, recCancel := context.WithTimeout(ctx, 15*time.Second)
			if _, recErr := mgr.Recover(recCtx); recErr != nil && stderr != nil {
				fmt.Fprintf(stderr, "factory: warning: startup session recovery: %v\n", recErr)
			}
			recCancel()
			defer func() {
				stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = mgr.CloseAll(stopCtx)
				_ = mgr.Close()
			}()
		}
	}
	ln, err := net.Listen(listenNet, listenAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listenAddr, err)
	}
	boundAddr := ln.Addr().String()
	if bridgeBind {
		_, actualPort, pErr := net.SplitHostPort(boundAddr)
		canonHost, _, hErr := net.SplitHostPort(canonical)
		if pErr == nil && hErr == nil {
			boundAddr = net.JoinHostPort(canonHost, actualPort)
		} else {
			boundAddr = canonical
		}
	}
	srv := &http.Server{Handler: newFactoryHandlerWithDeps(boundAddr, token, FactoryDeps{
		DataDir:         dataDir,
		DiscoverEngine:  discoverEngine,
		PickFolder:      defaultPickFolder,
		AuditStore:      auditStore,
		ClientStore:     clientStore,
		SecretStore:     secretStore,
		SessionManager:  sessionMgr,
		TerminalManager: terminalMgr,
		Broker:          broker,
		BlockedEvents:   blockedEvents,
		ACFService:      acfService,
		SnapshotManager: snapshotMgr,
		Logf:            logf,
	}), ReadHeaderTimeout: 5 * time.Second}
	startupURL := fmt.Sprintf("http://%s/?token=%s", boundAddr, token)
	fmt.Fprintln(stdout, startupURL)

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	if autoOpen && openBrowserFunc != nil {
		if err := openBrowserFunc(startupURL); err != nil && stderr != nil {
			fmt.Fprintf(stderr, "factory: note: could not open browser automatically (%v); open the URL printed above\n", err)
		}
	}
	select {
	case err = <-errCh:
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		err = <-errCh
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
