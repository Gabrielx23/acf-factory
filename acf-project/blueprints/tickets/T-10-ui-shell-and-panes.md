## T-10: React + TypeScript + Vite UI shell and Sessions panes

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `ui` (`[[ui]]` in `acf-project/kb/language/ui.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `cmd/factory/`, `internal/terminals/`

### Guardrails
- Decision records: `[[ADR-004-go-backend-sqlite]]`, `[[ADR-008-ui-acf-style]]`, `[[ADR-012-react-ts-vite-ui]]`
- Domain terms: `Session`, `Client`, `Harness`
- Containers (C2): `[[c2-acf-factory]]` (`Web UI`, `Factory Backend`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Scaffold the React + TypeScript + Vite SPA in `ui/` embedded into the Go binary via `go:embed`, styled with ACF flat yellow-and-ink CSS variables. Implement the Sessions screen with `xterm.js` (WebGL) terminal panes, tabs, up to 4 split panes, drag rearrange, focus mode, responsive breakpoints (`1280px`/`768px`), identity frames, and `Cmd+K`/`Ctrl+K` keyboard prefix.

### Definition of Done
- [ ] `ui/` initialized with React + TypeScript + Vite + `@xterm/xterm` + `@xterm/addon-webgl` + `@xterm/addon-fit` (and Vitest/Testing Library for UI unit tests), built into `ui/dist` and embedded into the Go binary (`internal/ui/` or `ui/embed.go`).
- [ ] Plain CSS variables in `ui/src/styles/tokens.css` implement ACF flat yellow-and-ink tokens (`--acf-yellow: #FFD600`, `--acf-ink: #111111`, `--acf-olive: #7A6300`, `--acf-olive-dark: #6B5600`, `--acf-paper: #FFFFFF`, `--acf-paper-2: #F5F3EA`, `--acf-muted: #6B6A63`), 0 px corners, 2 px ink borders, Inter + JetBrains Mono fonts, 120–160 ms colour-only transitions respecting `prefers-reduced-motion`.
- [ ] Sessions screen supports tabs, up to 4 split panes, drag-to-rearrange, focus mode, identity frames (client name + colour, harness, ticket; yellow outline on focused pane), and `Cmd+K` (macOS) / `Ctrl+K` (Linux) command prefix while passing all other keys (`Ctrl+C`, `Ctrl+D`, `Esc`) to the focused terminal.
- [ ] Responsive layout: `>= 1280px` full sidebar + up to 4 panes; `768px–1279px` icon sidebar + up to 2 panes; `< 768px` 1 pane + session list.
- [ ] UI tests cover pane limits (max 4), focus mode, responsive breakpoint logic, keyboard prefix isolation, and identity frame rendering.
- [ ] `tsc --noEmit` and `go vet ./...` pass; blind review returns `APPROVE`.

### Constraints
- Bounded context purity: `ui` holds no state the backend does not have; no CSS frameworks (Tailwind/etc.).
- Read `acf/rules/frontend.md` before building UI.

### Out of scope
- Overview, Client, Settings screens (`T-18`).
- ACF Knowledge, Decisions, Blueprints, Pipelines screens (`T-28`–`T-33`).

### Test plan
- UI unit/component tests in `ui/src/**/*.test.ts(x)` + `tsc --noEmit` + `vite build`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
