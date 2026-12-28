package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitAndGHWrappersAndBypasses(t *testing.T) {
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "bin")
	_ = os.MkdirAll(fakeBin, 0o755)
	realGit := filepath.Join(fakeBin, "git")
	_ = os.WriteFile(realGit, []byte("#!/bin/sh\n"), 0o755)

	var execPath string
	var execArgs []string
	execFn := func(p string, a, _ []string) error { execPath, execArgs = p, a; return nil }
	env := map[string]string{"PATH": "/usr/local/factory/bin:" + fakeBin}
	getenv := func(k string) string { return env[k] }

	var out, errBuf bytes.Buffer
	if rc := dispatch(context.Background(), "git", []string{"-C", "/work", "status"}, getenv, &out, &errBuf, execFn); rc != 0 || execPath != realGit || strings.Join(execArgs, " ") != "git -C /work status" {
		t.Fatalf("local git failed: rc=%d path=%q args=%v err=%q", rc, execPath, execArgs, errBuf.String())
	}
	// Unknown subcommand (including removed factory-forwarder) fails closed with exit 2.
	if rc := dispatch(context.Background(), "factory-forwarder", nil, getenv, &out, &errBuf, execFn); rc != 2 {
		t.Fatalf("factory-forwarder should no longer be handled by factory-helper: rc=%d", rc)
	}
	// Remote commands (including --attr-source, --git-dir, --work-tree, --no-pager) and alias bypasses must fail closed.
	blocked := [][]string{
		{"push"}, {"fetch"}, {"pull"}, {"clone", "x"}, {"ls-remote"},
		{"-C", "/work", "push", "origin"},
		{"-c", "user.name=a", "fetch"},
		{"--attr-source", "HEAD", "push"},
		{"--git-dir", "/work/.git", "--work-tree", "/work", "--no-pager", "push"},
		{"-c", "alias.p=push", "p"},
		{"-calias.p=push", "p"},
		{"--config-env", "alias.p=ENV", "p"},
		{"--config-env=alias.p=ENV", "p"},
	}
	for _, remoteArgs := range blocked {
		execPath = ""
		errBuf.Reset()
		if rc := dispatch(context.Background(), "git", remoteArgs, getenv, &out, &errBuf, execFn); rc == 0 || execPath != "" {
			t.Fatalf("args %v must fail closed without exec: rc=%d exec=%q", remoteArgs, rc, execPath)
		}
	}
	// Missing real git on PATH must fail closed.
	if rc := dispatch(context.Background(), "git", []string{"status"}, func(string) string { return "/usr/local/factory/bin" }, &out, &errBuf, execFn); rc == 0 {
		t.Fatal("missing real git on PATH must fail closed")
	}
	errBuf.Reset()
	if rc := dispatch(context.Background(), "gh", []string{"pr", "view"}, getenv, &out, &errBuf, execFn); rc == 0 {
		t.Fatalf("gh without broker must fail closed")
	}
	// Unreachable dead broker socket must fail closed.
	deadEnv := map[string]string{"ACF_GIT_BROKER_SOCK": filepath.Join(tmp, "dead.sock"), "ACF_GIT_BROKER_TOKEN": "tok"}
	if rc := dispatch(context.Background(), "gh", []string{"pr", "view"}, func(k string) string { return deadEnv[k] }, &out, &errBuf, execFn); rc == 0 {
		t.Fatal("unreachable broker socket must fail closed")
	}

	sock := filepath.Join(tmp, "broker.sock")
	if d, err := os.MkdirTemp("/tmp", "acf-brk-*"); err == nil {
		t.Cleanup(func() { _ = os.RemoveAll(d) })
		sock = filepath.Join(d, "b.sock")
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var gotAuth string
	var gotReq brokerReq
	respCode := 0
	respStatus := http.StatusOK
	respErr := ""
	malformed := false
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		w.WriteHeader(respStatus)
		if malformed {
			_, _ = io.WriteString(w, "{bad-json")
			return
		}
		_ = json.NewEncoder(w).Encode(brokerResp{ExitCode: respCode, Stdout: "broker-ok\n", Error: respErr})
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	env["ACF_GIT_BROKER_SOCK"], env["ACF_GIT_BROKER_TOKEN"] = sock, "tok-123"
	out.Reset()
	if rc := dispatch(context.Background(), "git", []string{"--attr-source", "HEAD", "push", "origin", "feat"}, getenv, &out, &errBuf, execFn); rc != 0 || gotAuth != "Bearer tok-123" || gotReq.Tool != "git" || out.String() != "broker-ok\n" {
		t.Fatalf("broker git push failed: rc=%d auth=%q req=%+v out=%q", rc, gotAuth, gotReq, out.String())
	}
	// Exit code 256 must clamp to 1 instead of wrapping modulo 256 to 0.
	respCode = 256
	if rc := dispatch(context.Background(), "gh", []string{"pr", "checks"}, getenv, &out, &errBuf, execFn); rc != 1 || gotReq.Tool != "gh" {
		t.Fatalf("exit_code 256 wrap check: rc=%d req=%+v", rc, gotReq)
	}
	// Non-200 HTTP, br.Error, and malformed JSON must all fail closed.
	respCode, respStatus, respErr = 0, http.StatusForbidden, "denied"
	if rc := dispatch(context.Background(), "gh", []string{"pr", "merge"}, getenv, &out, &errBuf, execFn); rc == 0 {
		t.Fatal("non-200 / br.Error broker response must fail closed")
	}
	respStatus, respErr, malformed = http.StatusOK, "", true
	if rc := dispatch(context.Background(), "gh", []string{"pr", "view"}, getenv, &out, &errBuf, execFn); rc == 0 {
		t.Fatal("malformed broker JSON must fail closed")
	}
}

func TestBrokerTCPTunnelViaEgressProxy(t *testing.T) {
	var gotTarget, gotPath, gotAuth string
	var gotReq brokerReq
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		req, err := http.ReadRequest(br)
		if err != nil || req.Method != http.MethodConnect {
			return
		}
		gotTarget = req.Host
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		innerReq, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		gotPath = innerReq.URL.Path
		gotAuth = innerReq.Header.Get("Authorization")
		_ = json.NewDecoder(innerReq.Body).Decode(&gotReq)
		body, _ := json.Marshal(brokerResp{ExitCode: 0, Stdout: "tcp-broker-ok\n"})
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n")
		_, _ = conn.Write(body)
	}()

	proxyURL := "http://" + ln.Addr().String()
	var out, errBuf bytes.Buffer
	execFn := func(string, []string, []string) error { return nil }

	// Valid CONNECT-tunneled broker request (with http:// scheme in ACF_EGRESS_PROXY).
	env := map[string]string{
		"ACF_GIT_BROKER_ADDR":    "host.acf.internal:49152",
		"ACF_GIT_BROKER_SESSION": "sess-42",
		"ACF_GIT_BROKER_TOKEN":   "tok-tcp",
		"ACF_EGRESS_PROXY":       proxyURL,
	}
	if rc := dispatch(context.Background(), "git", []string{"push", "origin", "feat"}, func(k string) string { return env[k] }, &out, &errBuf, execFn); rc != 0 {
		t.Fatalf("tcp broker git push failed: rc=%d stderr=%q", rc, errBuf.String())
	}
	if gotTarget != "host.acf.internal:49152" || gotPath != "/v1/sessions/sess-42/exec" || gotAuth != "Bearer tok-tcp" || gotReq.Tool != "git" || out.String() != "tcp-broker-ok\n" {
		t.Fatalf("unexpected tunneled request: target=%q path=%q auth=%q req=%+v out=%q", gotTarget, gotPath, gotAuth, gotReq, out.String())
	}

	// Fail closed on non-host.acf.internal target, missing session, or missing proxy.
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"raw ip", map[string]string{"ACF_GIT_BROKER_ADDR": "127.0.0.1:49152", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": proxyURL}},
		{"port zero", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:0", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": proxyURL}},
		{"port out of range", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:99999", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": proxyURL}},
		{"port non-numeric", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:abc", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": proxyURL}},
		{"crlf injection in addr", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:49152 HTTP/1.1\r\nHost: evil", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": proxyURL}},
		{"userinfo in addr", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:49152@evil:443", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": proxyURL}},
		{"proxy userinfo", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:49152", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": "http://user:pass@127.0.0.1:3128"}},
		{"proxy path", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:49152", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": "http://127.0.0.1:3128/path"}},
		{"proxy query", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:49152", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": "http://127.0.0.1:3128?q=1"}},
		{"proxy https scheme", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:49152", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": "https://127.0.0.1:3128"}},
		{"proxy missing port", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:49152", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": "127.0.0.1"}},
		{"missing session", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:49152", "ACF_GIT_BROKER_TOKEN": "t", "ACF_EGRESS_PROXY": proxyURL}},
		{"missing proxy", map[string]string{"ACF_GIT_BROKER_ADDR": "host.acf.internal:49152", "ACF_GIT_BROKER_SESSION": "s", "ACF_GIT_BROKER_TOKEN": "t"}},
	} {
		errBuf.Reset()
		if rc := dispatch(context.Background(), "gh", []string{"pr", "view"}, func(k string) string { return tc.env[k] }, &out, &errBuf, execFn); rc == 0 {
			t.Errorf("%s: expected non-zero exit", tc.name)
		}
	}
}
