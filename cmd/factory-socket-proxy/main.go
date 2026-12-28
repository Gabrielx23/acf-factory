package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(os.Stderr, "factory-socket-proxy: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	fs := flag.NewFlagSet("factory-socket-proxy", flag.ContinueOnError)
	listen := fs.String("listen", cmp.Or(strings.TrimSpace(os.Getenv("ACF_SOCKET_PROXY_LISTEN")), ":2375"), "listen address")
	upstream := fs.String("upstream", cmp.Or(strings.TrimSpace(os.Getenv("ACF_SOCKET_PROXY_UPSTREAM")), "/var/run/docker.sock"), "upstream Docker socket path")
	rootsCSV := fs.String("allowed-roots", strings.TrimSpace(os.Getenv("ACF_SOCKET_PROXY_ALLOWED_ROOTS")), "comma-separated allowed host client root paths")
	brokerDir := fs.String("broker-dir", strings.TrimSpace(os.Getenv("ACF_SOCKET_PROXY_BROKER_DIR")), "host-bindable git broker Unix socket directory")
	showVer := fs.Bool("version", false, "print version")
	if err := fs.Parse(os.Args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if *showVer {
		fmt.Println("factory-socket-proxy 0.1")
		return nil
	}
	var roots []string
	for _, r := range strings.Split(*rootsCSV, ",") {
		if r = strings.TrimSpace(r); r != "" {
			roots = append(roots, r)
		}
	}
	handler, err := runtime.NewSocketProxy(runtime.SocketProxyConfig{UpstreamSocket: *upstream, AllowedRoots: roots, BrokerSocketDir: *brokerDir})
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	}
}
