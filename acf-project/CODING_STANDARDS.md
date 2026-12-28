# Coding standards

Keep this file short. Let linters, formatters, and type checkers handle style rules. List only principles and conventions that tools do not check.

## Principles
- Deep modules: hide complexity behind small, clear interfaces. Avoid shallow wrappers that only forward calls.
- Locality of Behaviour (LoB): keep related behaviour, rules, and tests close together so a change is easy to follow in one place.
- KISS: pick the simplest solution that satisfies the ticket.
- YAGNI: implement only what the ticket asks for. Skip unused options and extra abstractions.
- Fail closed: when in doubt (engine missing, proxy down, contract unknown, malformed frontmatter, invalid path, missing approval), refuse safely and tell the user; never fall back silently to a less isolated mode.

## Stack and tooling
- Language / runtime:
  - Backend: Go (single binary serving local web app on `127.0.0.1`, state and append-only audit log in SQLite, no desktop wrapper; see `ADR-004`).
  - Frontend: React + TypeScript + Vite, embedded in the Go binary; `xterm.js` with WebGL for terminals; plain CSS variables for ACF style tokens, no CSS framework (see `ADR-008`, `ADR-012`).
- Formatter / linter:
  - Backend: `gofmt`, `go vet ./...`
  - Frontend: ESLint + TypeScript `tsc --noEmit` (configured in `ui/`)
- Test command:
  - Backend: `go test ./...`
  - Frontend: UI tests and contrast/keyboard checks (configured in `ui/`)
  - Security: automated security test suite (`S-01`–`S-25`) against a real container engine with two test clients (A and B) for both harnesses
  - Local pipeline entry point: `sh acf/scripts/local-pipeline.sh` (invokes `acf-project/local-checks.sh`)

## Project conventions
- **Bounded contexts:** Keep the 9 bounded contexts strictly separated (`clients`, `sessions`, `runtime`, `egress`, `git-broker`, `terminals`, `audit`, `ui`, `acf`). Only `runtime` calls the Docker Engine API; `ui` holds no state the backend does not have; `audit` is append-only; `acf` reads/writes only what `acf/CONTRACT.md` allows and keeps no shadow copy of ACF content.
- **Ticket size:** One bounded context per ticket, under 400 changed lines, with tests.
- **Host git safety:** Every host `git` invocation disables hooks, `core.fsmonitor`, `core.sshCommand`, and custom filters.
- **Local API hardening:** Bind strictly to `127.0.0.1`; enforce per-install auth token, `Origin`, and `Host` checks on HTTP and WebSocket endpoints (one WebSocket per session).
- **UI style (ACF tokens):** Flat yellow-and-ink design (`--acf-yellow: #FFD600`, `--acf-ink: #111111`, `--acf-olive: #7A6300`, `--acf-olive-dark: #6B5600`, `--acf-paper: #FFFFFF`, `--acf-paper-2: #F5F3EA`, `--acf-muted: #6B6A63`); 0 px corners, 2 px ink borders, 1 px table hairlines, no gradients or shadows; Inter (900 uppercase titles, 400–500 body) and JetBrains Mono (labels, ids, paths, buttons, terminals); 120–160 ms colour-only motion respecting `prefers-reduced-motion`; >= 4.5:1 contrast, 44 px hit targets, visible yellow focus outline, status always carries a word (never colour alone).
- **Safe note rendering:** Render KB notes (including any embedded HTML or `<script>`) as safe text/sanitised markup; nothing untrusted may execute in the browser (`S-24`).

## Error handling and logging
- Never write secrets, harness tokens, or API keys into client profiles, container images, stdout logs, or the audit log (`S-20`).
- Append session starts, stops, broker decisions, ACF status flips, snapshot restores, and shared-account warnings to the SQLite append-only audit log.
- Report malformed ACF files or frontmatter as unreadable with their file path; never crash a screen or server.
- Never guess token or cost metrics when a harness does not report them; record those fields empty.

<!-- Evidence: acf-project/kb/raw/processed/software-factory-plan.md, person: Gabriel (2026-12-21) -->
<!-- Template from the Agentic Coding Framework by Gabriel Slawski (CC BY 4.0) -->
