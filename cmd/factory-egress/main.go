package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/egress"
)

const version = "factory-egress 0.1"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(os.Stderr, "factory-egress: %v\n", err)
			os.Exit(1)
		}
	}
}

func envOr(getenv func(string) string, key, fallback string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return fallback
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "ctl" {
		return runCtl(ctx, args[1:], getenv, stdout, stderr)
	}
	fs := flag.NewFlagSet("factory-egress", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sock := fs.String("control-sock", envOr(getenv, "ACF_EGRESS_CONTROL_SOCK", "/run/egress/control.sock"), "internal Unix control socket path")
	bindHost := fs.String("bind-host", envOr(getenv, "ACF_EGRESS_BIND_HOST", ""), "optional non-wildcard default bind host for per-client listeners")
	hostTarget := fs.String("host-target", envOr(getenv, "ACF_EGRESS_HOST_TARGET", ""), "optional host target address for allowlisted host_ports")
	showVer := fs.Bool("version", false, "print version")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if *showVer {
		fmt.Fprintln(stdout, version)
		return nil
	}
	if *bindHost != "" {
		if err := egress.ValidateBindHost(*bindHost); err != nil {
			return err
		}
	}
	if *hostTarget != "" {
		if err := egress.ValidateHostTarget(*hostTarget); err != nil {
			return err
		}
	}

	proxy := egress.NewProxy(egress.ProxyConfig{DefaultBindHost: *bindHost, HostTarget: *hostTarget})
	ctrl, err := egress.NewControlServer(*sock, proxy)
	if err != nil {
		_ = proxy.Close(context.Background())
		return err
	}
	<-ctx.Done()

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(ctrl.Close(shutCtx), proxy.Close(shutCtx))
}

func runCtl(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("factory-egress ctl", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sock := fs.String("sock", envOr(getenv, "ACF_EGRESS_CONTROL_SOCK", "/run/egress/control.sock"), "internal Unix control socket path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return errors.New("usage: factory-egress ctl [-sock path] <health|clients|set-client|remove-client|events> ...")
	}
	cli := egress.NewControlClient(*sock)
	var out any
	var err error
	switch rest[0] {
	case "health":
		out, err = cli.Health(ctx)
	case "clients":
		out, err = cli.Clients(ctx)
	case "set-client":
		scFS := flag.NewFlagSet("set-client", flag.ContinueOnError)
		scFS.SetOutput(stderr)
		hostPortsRaw := scFS.String("host-ports", "", "comma-separated allowlisted host ports")
		if err = scFS.Parse(rest[1:]); err != nil {
			return err
		}
		scArgs := scFS.Args()
		if len(scArgs) < 2 || len(scArgs) > 3 {
			return errors.New("usage: set-client [-host-ports 5432,6379] <client-id> <host:port,...> [listen-addr]")
		}
		var allowlist []string
		for _, tok := range strings.Split(scArgs[1], ",") {
			if tok != "" {
				allowlist = append(allowlist, tok)
			}
		}
		var hostPorts []int
		for _, tok := range strings.Split(*hostPortsRaw, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			p, convErr := strconv.Atoi(tok)
			if convErr != nil {
				return fmt.Errorf("invalid host_port %q", tok)
			}
			hostPorts = append(hostPorts, p)
		}
		listenAddr := ""
		if len(scArgs) == 3 {
			listenAddr = scArgs[2]
		}
		out, err = cli.SetClientWithHostPorts(ctx, scArgs[0], allowlist, hostPorts, listenAddr)
	case "remove-client":
		if len(rest) != 2 {
			return errors.New("usage: remove-client <client-id>")
		}
		if err = cli.RemoveClient(ctx, rest[1]); err == nil {
			out = map[string]bool{"removed": true}
		}
	case "events":
		clientID := ""
		if len(rest) == 2 {
			clientID = rest[1]
		} else if len(rest) > 2 {
			return errors.New("usage: events [client-id]")
		}
		out, err = cli.BlockedEvents(ctx, clientID)
	default:
		return fmt.Errorf("unknown ctl command %q", rest[0])
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(out)
}
