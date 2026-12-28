## T-09: Container TTY attachment and terminal streaming

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `terminals` (`[[terminals]]` in `acf-project/kb/language/terminals.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/runtime/session.go`, `cmd/factory/main.go` (or `internal/server/`)

### Guardrails
- Decision records: `[[ADR-004-go-backend-sqlite]]`, `[[ADR-008-ui-acf-style]]`, `[[ADR-012-react-ts-vite-ui]]`
- Domain terms: `Session`, `Harness`, `Client`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Web UI`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement backend TTY attachment, per-session WebSocket streaming (with token, `Origin`, and `Host` validation), 10,000-line ring-buffer scrollback, resize reflow, and output throttling in `internal/terminals`. Expose a clean terminal streaming endpoint and `xterm.js` WebGL client hook/component ready for the UI shell.

### Definition of Done
- [ ] `internal/terminals` manages per-session PTY/TTY attachment over Docker Engine attach/exec+resize APIs (`POST /containers/{id}/attach` or `POST /containers/{id}/exec` + `POST /exec/{id}/resize` / `POST /containers/{id}/resize`), streaming stdin/stdout cleanly without mixing streams between sessions.
- [ ] Maintains a 10,000-line bounded scrollback ring buffer per session on the backend so browser reload, second window, or sleep restores prior output.
- [ ] Enforces one WebSocket connection per session (or last-focused input ownership when mirrored) and validates per-install auth token, `Origin`, and `Host` on WebSocket upgrade (`S-13`).
- [ ] Supports resize messages (`cols`, `rows`) forwarded to the container TTY before redraw, and per-pane output throttling/coalescing so noisy builds cannot freeze the UI.
- [ ] Unit tests (`internal/terminals/terminals_test.go`) cover scrollback ring buffer (10,000-line cap & replay), stream isolation between two sessions, resize message handling, output throttling, and `Origin`/`Host`/token rejection (`S-13`).
- [ ] Stay under 400 changed lines for production code in `internal/terminals`; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Bounded context purity: `internal/terminals` handles TTY streams, scrollback, resize, and WebSocket framing; container attach/resize calls go through a narrow `Runtime` interface.
- Use Go standard library (or minimal RFC 6455 WebSocket implementation in stdlib/clean package if needed; prefer stdlib `net/http` hijack for RFC 6455 if `go.mod` unchanged, or minimal dependency if justified).

### Out of scope
- Full React UI layout, tabs, split panes (`T-10`).
- Harness login flow (`T-11`).

### Test plan
- Unit tests in `internal/terminals/terminals_test.go` using fake TTY streams and `httptest.Server` WebSocket handshake tests.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
