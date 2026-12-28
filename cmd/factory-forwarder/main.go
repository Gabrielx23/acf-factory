package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	forwarderVersion    = "factory-forwarder 0.1 (factory-helper 0.1)"
	hostTargetAlias     = "host.acf.internal"
	connectHandshakeTTL = 5 * time.Second
)

type forwardRule struct {
	listen string
	target string
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) printf(format string, args ...any) {
	if s.w == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = fmt.Fprintf(s.w, format, args...)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(os.Stderr, "factory-forwarder: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("factory-forwarder", flag.ContinueOnError)
	fs.SetOutput(stderr)
	proxyAddr := fs.String("proxy", getenv("ACF_EGRESS_PROXY"), "egress HTTP CONNECT proxy host:port")
	hostPorts := fs.String("host-ports", getenv("ACF_HOST_PORTS"), "comma-separated allowlisted host ports to bind on 127.0.0.1")
	forwards := fs.String("forward", getenv("ACF_PORT_FORWARDS"), "comma-separated <port>=<host:port> rules")
	readyFile := fs.String("ready-file", "", "optional file path written once all listeners are bound")
	showVer := fs.Bool("version", false, "print version")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if *showVer {
		fmt.Fprintln(stdout, forwarderVersion)
		return nil
	}

	proxy, err := parseProxyAddr(*proxyAddr)
	if err != nil {
		return err
	}
	rules, err := parseRules(*hostPorts, *forwards)
	if err != nil {
		return err
	}

	lns := make([]net.Listener, 0, len(rules))
	for _, r := range rules {
		ln, err := net.Listen("tcp4", r.listen)
		if err != nil {
			for _, l := range lns {
				_ = l.Close()
			}
			return fmt.Errorf("bind %s: %w", r.listen, err)
		}
		lns = append(lns, ln)
	}
	if rf := strings.TrimSpace(*readyFile); rf != "" {
		if err := os.WriteFile(rf, []byte("ready\n"), 0o600); err != nil {
			for _, l := range lns {
				_ = l.Close()
			}
			return fmt.Errorf("write ready file %s: %w", rf, err)
		}
	}

	errLog := &syncWriter{w: stderr}
	var wg sync.WaitGroup
	for i, ln := range lns {
		r := rules[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveForward(ctx, ln, proxy, r, errLog, &wg)
		}()
	}

	<-ctx.Done()
	for _, ln := range lns {
		_ = ln.Close()
	}
	wg.Wait()
	return nil
}

func parseRules(hostPortsRaw, forwardsRaw string) ([]forwardRule, error) {
	if strings.ContainsAny(hostPortsRaw, "\r\n") || strings.ContainsAny(forwardsRaw, "\r\n") {
		return nil, errors.New("forward rules cannot contain control characters")
	}
	var rules []forwardRule
	seenListen := make(map[string]struct{})
	addRule := func(r forwardRule) error {
		if _, dup := seenListen[r.listen]; dup {
			return fmt.Errorf("duplicate local listen address %q", r.listen)
		}
		seenListen[r.listen] = struct{}{}
		rules = append(rules, r)
		return nil
	}

	for _, tok := range strings.Split(hostPortsRaw, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		port, err := parseStrictPort(tok, false)
		if err != nil {
			return nil, fmt.Errorf("invalid host_port %q: %w", tok, err)
		}
		p := strconv.Itoa(port)
		if err := addRule(forwardRule{
			listen: net.JoinHostPort("127.0.0.1", p),
			target: net.JoinHostPort(hostTargetAlias, p),
		}); err != nil {
			return nil, err
		}
	}

	for _, tok := range strings.Split(forwardsRaw, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		r, err := parseForwardSpec(tok)
		if err != nil {
			return nil, err
		}
		if err := addRule(r); err != nil {
			return nil, err
		}
	}

	if len(rules) == 0 {
		return nil, errors.New("at least one rule required (--host-ports/ACF_HOST_PORTS or --forward/ACF_PORT_FORWARDS)")
	}
	return rules, nil
}

func parseProxyAddr(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || hasUnsafeChars(raw) {
		return "", errors.New("valid egress proxy required (--proxy or ACF_EGRESS_PROXY)")
	}
	s := raw
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return "", fmt.Errorf("invalid proxy URL %q (only http:// or bare host:port supported)", raw)
		}
		s = u.Host
	}
	return validateHostPortClean(s, false)
}

func parseForwardSpec(spec string) (forwardRule, error) {
	if spec == "" || hasUnsafeChars(spec) {
		return forwardRule{}, fmt.Errorf("invalid forward spec %q (want <port>=<host:port>)", spec)
	}
	left, targetRaw, ok := strings.Cut(spec, "=")
	if !ok || left == "" || targetRaw == "" {
		return forwardRule{}, fmt.Errorf("invalid forward spec %q (want <port>=<host:port>)", spec)
	}
	target, err := validateHostPortClean(targetRaw, false)
	if err != nil {
		return forwardRule{}, fmt.Errorf("invalid target %q: %w", targetRaw, err)
	}
	host, portStr := "127.0.0.1", left
	if strings.Contains(left, ":") {
		if host, portStr, err = net.SplitHostPort(left); err != nil || host != "127.0.0.1" {
			return forwardRule{}, fmt.Errorf("refusing non-loopback listen spec %q (only 127.0.0.1 allowed)", left)
		}
	}
	listen, err := validateHostPortClean(net.JoinHostPort(host, portStr), true)
	if err != nil {
		return forwardRule{}, fmt.Errorf("invalid listen spec %q: %w", left, err)
	}
	return forwardRule{listen: listen, target: target}, nil
}

func validateHostPortClean(addr string, allowZeroPort bool) (string, error) {
	if addr == "" || hasUnsafeChars(addr) {
		return "", fmt.Errorf("unsafe characters in address %q", addr)
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil || host == "" || hasUnsafeChars(host) || strings.ContainsAny(host, "/@?#") {
		return "", fmt.Errorf("invalid host:port %q", addr)
	}
	if _, err := parseStrictPort(portStr, allowZeroPort); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, portStr), nil
}

func parseStrictPort(portStr string, allowZero bool) (int, error) {
	minPort := 1
	if allowZero {
		minPort = 0
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < minPort || port > 65535 || strconv.Itoa(port) != portStr {
		return 0, fmt.Errorf("invalid port %q", portStr)
	}
	return port, nil
}

func hasUnsafeChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return true
		}
	}
	return false
}

func serveForward(ctx context.Context, ln net.Listener, proxyAddr string, rule forwardRule, errLog *syncWriter, wg *sync.WaitGroup) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			tunnelCONNECT(ctx, c, proxyAddr, rule, errLog)
		}()
	}
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

func tunnelCONNECT(ctx context.Context, client net.Conn, proxyAddr string, rule forwardRule, errLog *syncWriter) {
	defer client.Close()
	upstream, err := (&net.Dialer{Timeout: connectHandshakeTTL}).DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		errLog.printf("factory-forwarder: %s -> %s: forward-down (egress proxy %s unreachable: %v)\n", rule.listen, rule.target, proxyAddr, err)
		return
	}
	defer upstream.Close()
	if err := upstream.SetDeadline(time.Now().Add(connectHandshakeTTL)); err != nil {
		return
	}
	if _, err := fmt.Fprintf(upstream, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", rule.target, rule.target); err != nil {
		errLog.printf("factory-forwarder: %s -> %s: forward-down (write CONNECT failed: %v)\n", rule.listen, rule.target, err)
		return
	}
	br := bufio.NewReader(upstream)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		errLog.printf("factory-forwarder: %s -> %s: forward-down (proxy handshake failed: %v)\n", rule.listen, rule.target, err)
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		reason := resp.Header.Get("X-ACF-Egress-Reason")
		if resp.StatusCode == http.StatusForbidden {
			errLog.printf("factory-forwarder: %s -> %s: egress denied (HTTP %d %s)\n", rule.listen, rule.target, resp.StatusCode, reason)
		} else {
			errLog.printf("factory-forwarder: %s -> %s: connection refused / host service down (HTTP %d %s)\n", rule.listen, rule.target, resp.StatusCode, reason)
		}
		return
	}
	if err := upstream.SetDeadline(time.Time{}); err != nil {
		return
	}

	stop := context.AfterFunc(ctx, func() {
		_ = client.Close()
		_ = upstream.Close()
	})
	defer stop()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, client)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, br)
		closeWrite(client)
	}()
	wg.Wait()
}
