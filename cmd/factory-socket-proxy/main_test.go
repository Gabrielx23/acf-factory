package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/runtime"
)

func TestSocketProxyCLIFlagsAndValidation(t *testing.T) {
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })

	os.Args = []string{"factory-socket-proxy", "--version"}
	if err := run(context.Background()); err != nil {
		t.Fatalf("--version failed: %v", err)
	}

	os.Args = []string{"factory-socket-proxy", "--allowed-roots", "/"}
	if err := run(context.Background()); err == nil {
		t.Fatal("expected error refusing '/' as allowed root")
	}

	os.Args = []string{"factory-socket-proxy", "unexpected"}
	if err := run(context.Background()); err == nil {
		t.Fatal("expected error on unexpected positional arg")
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" {
			_, _ = w.Write([]byte("OK"))
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer upstream.Close()
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	h, err := runtime.NewSocketProxy(runtime.SocketProxyConfig{UpstreamURL: u, AllowedRoots: []string{t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/build", strings.NewReader("tar")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /build = %d, want 403", rec.Code)
	}
}
