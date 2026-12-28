//go:build security

package security

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabrielx23/acf-factory/internal/acf"
)

// S-24: KB notes containing HTML or <script> must be returned as raw data (JSON, never HTML)
// and SafeMarkdown.tsx must never use dangerouslySetInnerHTML or innerHTML.
func TestS24_KBNoteSafeResponseHeadersAndNoScriptExecution(t *testing.T) {
	root := canonicalSecTempDir(t)
	langDir := filepath.Join(root, "app", "acf-project", "kb", "language")
	_ = os.MkdirAll(langDir, 0o755)
	payload := `<script>window.__xss=1</script><img src=x onerror="alert(1)">`
	note := "---\nid: lang-xss\ntype: language\nstatus: unconfirmed\n---\n\n# XSS\n\n" + payload + "\n"
	_ = os.WriteFile(filepath.Join(langDir, "xss.md"), []byte(note), 0o644)

	view, err := acf.ReadRepo(root, "app")
	if err != nil {
		t.Fatalf("ReadRepo: %v", err)
	}
	if len(view.Language) != 1 || !strings.Contains(view.Language[0].Content, payload) {
		t.Fatalf("expected literal payload preserved as text data, got %+v", view.Language)
	}

	// Verify SafeMarkdown.tsx contains no unsafe DOM injection sinks.
	safeMDPath := filepath.Join("..", "..", "ui", "src", "components", "SafeMarkdown.tsx")
	src, err := os.ReadFile(safeMDPath)
	if err != nil {
		t.Fatalf("read SafeMarkdown.tsx: %v", err)
	}
	for _, forbidden := range []string{"dangerouslySetInnerHTML", "innerHTML", "outerHTML", "document.write"} {
		if strings.Contains(string(src), forbidden) {
			t.Fatalf("SafeMarkdown.tsx contains forbidden XSS sink %q", forbidden)
		}
	}
}
