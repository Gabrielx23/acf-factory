package sessions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWorktreeRejectsMaliciousGitConfigKeys(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name, snippet string
	}{
		{"core.gitProxy", "[core]\n\tgitProxy = /bin/sh\n"},
		{"core.editor", "[core]\n\teditor = /bin/sh\n"},
		{"url.insteadOf", "[url \"file:///etc/\"]\n\tinsteadOf = https://example.com/\n"},
		{"diff.textconv", "[diff \"evil\"]\n\ttextconv = /bin/sh\n"},
		{"merge.driver", "[merge \"evil\"]\n\tdriver = /bin/sh\n"},
		{"remote.uploadpack", "[remote \"origin\"]\n\tuploadpack = /bin/sh\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			initTestRepo(t, root)
			cfg := filepath.Join(root, ".git", "config")
			f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.WriteString("\n" + tc.snippet)
			_ = f.Close()
			if _, err := CreateWorktree(ctx, root, ".", "T-bad", "feat/t-bad"); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("expected ErrInvalidRequest for %s, got %v", tc.name, err)
			}
		})
	}

	t.Run("escaping_alternates", func(t *testing.T) {
		base := t.TempDir()
		root := filepath.Join(base, "client")
		outside := filepath.Join(base, "outside-obj")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		initTestRepo(t, root)
		alt := filepath.Join(root, ".git", "objects", "info", "alternates")
		if err := os.MkdirAll(filepath.Dir(alt), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(alt, []byte(outside+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := CreateWorktree(ctx, root, ".", "T-alt", "feat/t-alt"); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("expected ErrInvalidRequest for escaping alternates, got %v", err)
		}
	})
}
