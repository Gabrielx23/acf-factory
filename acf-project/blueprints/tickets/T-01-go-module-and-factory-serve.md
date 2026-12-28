## T-01: Go module scaffold and hardened `factory serve`

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` (`[[runtime]]` in `acf-project/kb/language/runtime.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-004-go-backend-sqlite]]`, `[[ADR-006-supported-platforms]]`, `[[ADR-009-public-repo-apache2]]`, `[[ADR-013-local-verification-and-push-gate]]`
- Domain terms: `Engine` (boundary reference only; discovery is `T-02`)
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Initialize the Go module (`github.com/Gabrielx23/acf-factory`) and implement `factory serve` bound strictly to `127.0.0.1` with executable-adjacent editable data storage and local HTTP hardening (`S-13`). Deliver automated unit tests and a green local verification pipeline (`acf/scripts/local-pipeline.sh`).

### Definition of Done
- [ ] `go.mod` defines module `github.com/Gabrielx23/acf-factory` with zero unnecessary external dependencies (standard library suffices for `T-01`).
- [ ] `cmd/factory` implements `factory serve` with flags `--addr` (default `127.0.0.1:7337`) and `--data-dir` (default `<dir-of-executable>/data`, overridable via `ACF_FACTORY_DATA_DIR` or `--data-dir`), refusing any non-loopback bind address (`0.0.0.0`, LAN IP, external hostname) with a clear error and non-zero exit.
- [ ] On first start, `factory serve` creates `<data-dir>` (`0700`) and a cryptographically random per-install token file (`<data-dir>/auth.token`, `0600`), reuses it on subsequent starts, and prints the clickable startup URL (`http://127.0.0.1:<port>/?token=<token>`) without logging the token on later API requests.
- [ ] Local HTTP security middleware enforces all `S-13` controls:
  - `Host` header must match the bound loopback host/port (rejects DNS rebinding hostnames with `403`).
  - `Origin` header, when present, must match the server's exact loopback origin (rejects cross-origin browser requests with `403`).
  - Token auth accepts `GET /?token=<token>` (sets `HttpOnly; SameSite=Strict; Path=/` cookie using constant-time comparison and redirects `303` to `/`), valid auth cookie, or `Authorization: Bearer <token>`; unauthenticated requests to `/api/*` return `401`.
- [ ] Minimal authenticated `GET /api/health` returns JSON `{"status":"ok"}` and `GET /` serves a minimal placeholder page (until `T-10` embeds the React SPA).
- [ ] `go vet ./...`, `go test ./...`, and `sh acf/scripts/local-pipeline.sh` all pass cleanly.
- [ ] `session-sync` checked KB and metrics.

### Constraints
- Follow `acf/rules/coding.md` and `acf-project/CODING_STANDARDS.md` (deep modules, KISS, YAGNI, fail closed).
- Keep total diff under 400 changed lines.
- **Permission gate note:** Creating `go.mod` (dependency manifest) and establishing the local HTTP auth contract (`ACF_CHARTER.md` human signoff gate) were explicitly approved by Gabriel during kickoff (2026-12-21); do not add third-party dependencies or modify other gated paths without asking again.
- Never write the auth token to error responses or request logs.
- Use `crypto/rand` and `crypto/subtle.ConstantTimeCompare` for token generation and verification.

### Out of scope
- Container engine discovery or Docker Engine API calls (deferred to `T-02`).
- SQLite database setup or audit log storage (deferred to `T-16`).
- Client profile loading/validation (deferred to `T-04`).
- React/TypeScript/Vite frontend scaffold or `xterm.js` WebSockets (deferred to `T-09`/`T-10`).
- GitHub Actions CI workflows (Phase 1 is local-only per kickoff decision).

### Test plan
- Unit tests (`go test ./...`) covering:
  - Loopback bind validation: accepts `127.0.0.1:0`, `127.0.0.1:7337`, `[::1]:7337`; refuses `0.0.0.0:7337`, `:7337`, `192.168.1.10:7337`, `example.com:7337`.
  - Data directory resolution: defaults to `<executable-dir>/data`, respects `ACF_FACTORY_DATA_DIR`, and `--data-dir` overrides env.
  - Per-install token lifecycle: generated once with `0600` perms, persisted and reused across restarts.
  - Auth & `S-13` middleware:
    - Unauthenticated `GET /api/health` → `401`.
    - `Authorization: Bearer <valid>` → `200`; wrong bearer → `401`.
    - `GET /?token=<valid>` → `303` to `/` with `HttpOnly; SameSite=Strict` cookie; subsequent `GET /api/health` with cookie → `200`; wrong query token → `401`.
    - Foreign `Host: evil.test` → `403` even with valid token.
    - Foreign `Origin: https://evil.test` → `403` even with valid cookie/token; matching loopback `Origin` → `200`.
- Run `sh acf/scripts/local-pipeline.sh` and confirm `go vet`, `go test`, and KB link checks all pass.

### Owner
Gabriel (approved 2026-12-21)

### Definition of Ready check
- [x] Names one bounded context (`runtime`) and its language file (`acf-project/kb/language/runtime.md`).
- [x] Lists applicable decision records, domain terms, and C2 container.
- [x] Goal is two sentences.
- [x] Every DoD item is verifiable by test or reviewer.
- [x] Includes Out of scope and Test plan.
- [x] No open BP-1 risk applies to this ticket.
- [x] Approved by Gabriel (2026-12-21).
