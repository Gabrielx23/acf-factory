package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const helperVersion = "factory-helper 0.1"

var (
	remoteGitCmds = map[string]bool{
		"push": true, "fetch": true, "pull": true, "clone": true, "ls-remote": true,
	}
	gitValFlags = map[string]bool{
		"-C": true, "-c": true, "--git-dir": true, "--work-tree": true,
		"--namespace": true, "--super-prefix": true, "--config-env": true, "--attr-source": true,
	}
)

type brokerReq struct {
	Tool string   `json:"tool"`
	Args []string `json:"args"`
	Cwd  string   `json:"cwd"`
}

type brokerResp struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Error    string `json:"error"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	mode, args := filepath.Base(os.Args[0]), os.Args[1:]
	if mode == "factory-helper" && len(args) > 0 {
		mode, args = args[0], args[1:]
	}
	os.Exit(dispatch(ctx, mode, args, os.Getenv, os.Stdout, os.Stderr, syscall.Exec))
}

func dispatch(ctx context.Context, mode string, args []string, getenv func(string) string, stdout, stderr io.Writer, execFn func(string, []string, []string) error) int {
	switch mode {
	case "git":
		_, remote, err := classifyGit(args)
		if err != nil {
			fmt.Fprintf(stderr, "factory git wrapper: %v\n", err)
			return 1
		}
		if remote {
			return runBroker(ctx, "git", args, getenv, stdout, stderr)
		}
		realGit, err := findRealBinary("git", getenv("PATH"))
		if err != nil {
			fmt.Fprintf(stderr, "factory git wrapper: %v\n", err)
			return 1
		}
		if err := execFn(realGit, append([]string{"git"}, args...), os.Environ()); err != nil {
			fmt.Fprintf(stderr, "factory git wrapper: exec %s: %v\n", realGit, err)
			return 1
		}
		return 0
	case "gh":
		return runBroker(ctx, "gh", args, getenv, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "usage: git|gh [args...] (%s)\n", helperVersion)
		return 2
	}
}

func classifyGit(args []string) (string, bool, error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				return args[i+1], remoteGitCmds[args[i+1]], nil
			}
			return "", false, nil
		}
		if a == "-c" || a == "--config-env" {
			if i+1 >= len(args) {
				return "", false, fmt.Errorf("missing value for %s", a)
			}
			if isAliasConfig(args[i+1]) {
				return "", false, errors.New("refusing inline git alias configuration")
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "-c") && len(a) > 2 {
			if isAliasConfig(a[2:]) {
				return "", false, errors.New("refusing inline git alias configuration")
			}
			continue
		}
		if val, ok := strings.CutPrefix(a, "--config-env="); ok {
			if isAliasConfig(val) {
				return "", false, errors.New("refusing inline git alias configuration")
			}
			continue
		}
		if gitValFlags[a] {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a, remoteGitCmds[a], nil
	}
	return "", false, nil
}

func isAliasConfig(kv string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(kv)), "alias.")
}

func findRealBinary(name, pathEnv string) (string, error) {
	self, _ := os.Executable()
	selfReal, _ := filepath.EvalSymlinks(self)
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" || filepath.Clean(dir) == "/usr/local/factory/bin" {
			continue
		}
		cand := filepath.Join(dir, name)
		fi, err := os.Stat(cand)
		if err != nil || fi.IsDir() || fi.Mode().Perm()&0o111 == 0 {
			continue
		}
		if real, err := filepath.EvalSymlinks(cand); err == nil && selfReal != "" && real == selfReal {
			continue
		}
		return cand, nil
	}
	return "", fmt.Errorf("real %s binary not found in PATH", name)
}

func runBroker(ctx context.Context, tool string, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	sock := strings.TrimSpace(getenv("ACF_GIT_BROKER_SOCK"))
	addr := strings.TrimSpace(getenv("ACF_GIT_BROKER_ADDR"))
	sessID := strings.TrimSpace(getenv("ACF_GIT_BROKER_SESSION"))
	tok := strings.TrimSpace(getenv("ACF_GIT_BROKER_TOKEN"))
	if tok == "" || (sock == "" && addr == "") {
		fmt.Fprintf(stderr, "factory %s wrapper: git broker unavailable (ACF_GIT_BROKER_SOCK and ACF_GIT_BROKER_TOKEN required)\n", tool)
		return 1
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "factory %s wrapper: resolve cwd: %v\n", tool, err)
		return 1
	}
	body, err := json.Marshal(brokerReq{Tool: tool, Args: args, Cwd: cwd})
	if err != nil {
		fmt.Fprintf(stderr, "factory %s wrapper: encode request: %v\n", tool, err)
		return 1
	}
	targetURL := "http://broker/v1/exec"
	var dialFn func(context.Context, string, string) (net.Conn, error)
	if sock != "" {
		dialFn = func(dctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(dctx, "unix", sock)
		}
	} else {
		validAddr, err := validateBrokerTargetAddr(addr)
		if err != nil {
			fmt.Fprintf(stderr, "factory %s wrapper: invalid broker address %q (%v)\n", tool, addr, err)
			return 1
		}
		if sessID == "" {
			fmt.Fprintf(stderr, "factory %s wrapper: git broker unavailable (ACF_GIT_BROKER_SESSION required for TCP transport)\n", tool)
			return 1
		}
		proxyAddr := strings.TrimSpace(getenv("ACF_EGRESS_PROXY"))
		if proxyAddr == "" {
			fmt.Fprintf(stderr, "factory %s wrapper: git broker unavailable (ACF_EGRESS_PROXY required for TCP transport)\n", tool)
			return 1
		}
		targetURL = "http://broker/v1/sessions/" + url.PathEscape(sessID) + "/exec"
		dialFn = func(dctx context.Context, _, _ string) (net.Conn, error) {
			return dialProxyTunnel(dctx, proxyAddr, validAddr)
		}
	}
	tr := &http.Transport{DialContext: dialFn}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(stderr, "factory %s wrapper: %v\n", tool, err)
		return 1
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "factory %s wrapper: broker unreachable: %v\n", tool, err)
		return 1
	}
	defer resp.Body.Close()
	var br brokerResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&br); err != nil {
		fmt.Fprintf(stderr, "factory %s wrapper: invalid broker response (HTTP %d): %v\n", tool, resp.StatusCode, err)
		return 1
	}
	_, _ = io.WriteString(stdout, br.Stdout)
	_, _ = io.WriteString(stderr, br.Stderr)
	if resp.StatusCode != http.StatusOK || br.Error != "" {
		if br.Error != "" {
			fmt.Fprintf(stderr, "factory %s wrapper: %s\n", tool, br.Error)
		}
		if br.ExitCode >= 1 && br.ExitCode <= 255 {
			return br.ExitCode
		}
		return 1
	}
	if br.ExitCode == 0 {
		return 0
	}
	if br.ExitCode >= 1 && br.ExitCode <= 255 {
		return br.ExitCode
	}
	return 1
}

func validateBrokerTargetAddr(raw string) (string, error) {
	if raw == "" || hasUnsafeChars(raw) {
		return "", errors.New("must use host.acf.internal:<port>")
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil || !strings.EqualFold(host, "host.acf.internal") {
		return "", errors.New("must use host.acf.internal:<port>")
	}
	port, err := parseStrictPort(portStr)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort("host.acf.internal", strconv.Itoa(port)), nil
}

func parseProxyAddr(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || hasUnsafeChars(raw) {
		return "", errors.New("valid ACF_EGRESS_PROXY required")
	}
	s := raw
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return "", fmt.Errorf("invalid ACF_EGRESS_PROXY %q (only http:// or bare host:port supported)", raw)
		}
		s = u.Host
	}
	if s == "" || hasUnsafeChars(s) {
		return "", fmt.Errorf("invalid ACF_EGRESS_PROXY %q", raw)
	}
	host, portStr, err := net.SplitHostPort(s)
	if err != nil || host == "" || hasUnsafeChars(host) || strings.ContainsAny(host, "/@?#") {
		return "", fmt.Errorf("invalid ACF_EGRESS_PROXY %q", raw)
	}
	if _, err := parseStrictPort(portStr); err != nil {
		return "", fmt.Errorf("invalid ACF_EGRESS_PROXY %q: %w", raw, err)
	}
	return net.JoinHostPort(host, portStr), nil
}

func parseStrictPort(portStr string) (int, error) {
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portStr {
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

func dialProxyTunnel(ctx context.Context, proxyAddr, targetAddr string) (net.Conn, error) {
	validTarget, err := validateBrokerTargetAddr(targetAddr)
	if err != nil {
		return nil, err
	}
	dialAddr, err := parseProxyAddr(proxyAddr)
	if err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", dialAddr)
	if err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", validTarget, validTarget); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("egress proxy refused broker tunnel (%s)", resp.Status)
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: io.MultiReader(br, conn)}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
