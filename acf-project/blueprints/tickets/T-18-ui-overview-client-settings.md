## T-18: Overview, Client, and Settings screens in ACF style

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `ui` (`[[ui]]` in `acf-project/kb/language/ui.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `ui/src/`, `internal/clients/`, `internal/runtime/engine.go`, `internal/sessions/`

### Guardrails
- Decision records: `[[ADR-008-ui-acf-style]]`, `[[ADR-012-react-ts-vite-ui]]`
- Domain terms: `Client`, `Client profile`, `Session`, `Engine`, `Allowlist`, `Login volume`
- Containers (C2): `[[c2-acf-factory]]` (`Web UI`, `Factory Backend`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Build the Overview, Client, and Settings screens in `ui/` using the ACF flat yellow-and-ink design tokens, backed by `Factory Backend` HTTP APIs. Ensure every interactive control meets >= 4.5:1 contrast, 44 px minimum hit targets, visible yellow keyboard focus outlines, and status labels that always include text alongside colour.

### Definition of Done
- [ ] Backend HTTP API routes (`/api/clients`, `/api/sessions`, `/api/engine`, `/api/broker/pending`) wired in Go with token/`Origin`/`Host` middleware.
- [ ] **Overview screen**: lists clients, running sessions (with one-click jump/stop), and pending items (git write approvals, broken profiles, blocked hosts).
- [ ] **Client screen**: displays and edits client profile (repos, login volumes, allowlist, limits, git policy), triggers harness login, and adds ticket worktrees.
- [ ] **Settings screen**: displays discovered engine (`Docker Desktop` / `Docker Engine` / `Podman`), version, memory, and default caps.
- [ ] Accessibility & style checks: `>= 4.5:1` contrast, `>= 44px` hit targets on buttons/nav items, visible `#FFD600` focus outline, status badges always carrying a word, and UI tests verifying rendering, keyboard navigation, and contrast/target helpers.
- [ ] `tsc --noEmit` and `go vet ./...` pass; blind review returns `APPROVE`.

### Constraints
- Bounded context purity: `ui` holds no state the backend does not have; no CSS framework.

### Out of scope
- ACF Knowledge/Decisions/Blueprints/Pipelines screens (`T-28`–`T-33`).

### Test plan
- UI component + accessibility tests in `ui/src/` + Go API handler tests.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
