## T-11: Harness login flow inside client sessions

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `sessions` (`[[sessions]]` in `acf-project/kb/language/sessions.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/sessions/`, `internal/clients/clients.go`, `internal/runtime/session.go`

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-007-phase1-harnesses]]`
- Domain terms: `Harness`, `Login volume`, `Client`, `Session`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement interactive harness login session orchestration in `internal/sessions` for `claude` (`CLAUDE_CONFIG_DIR`) and `agy` (`~/.gemini` without D-Bus/Secret Service). Ensure tokens persist only in the client's chosen login volume, and detect shared login volumes across clients to require explicit acknowledgment and emit a warning record.

### Definition of Done
- [ ] `Manager.StartLoginSession(ctx, clientID, harness, confirmShared)` starts an ephemeral session container mounting only the selected client's login volume for `harness` (`claude` -> `$HOME/.claude` / `CLAUDE_CONFIG_DIR`, `agy` -> `$HOME/.gemini`) and runs the harness login command (`claude auth login` / `agy login --no-browser` or interactive shell fallback).
- [ ] Detects if the target `LoginVolume` is already referenced by another client profile in `clients.Store.List()`: refuses unless `confirmShared == true`, and returns/records a `SharedAccountWarning` event (`ClientID`, `OtherClientIDs`, `Harness`, `LoginVolume`) for the audit log.
- [ ] Checks login status (`HasLoginToken` / volume non-empty marker or harness status check) and surfaces `"log in again"` state when expired/missing without touching host `~/.claude` or `~/.gemini`.
- [ ] Unit tests (`internal/sessions/login_test.go`) cover `claude` and `agy` login session start, shared-account refusal when unconfirmed, warning emission when confirmed, and host-config isolation.
- [ ] Stay under 400 changed lines in `internal/sessions`; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Bounded context purity: `internal/sessions` only; calls `Runtime` interface, never Docker Engine directly.
- Never write or log harness tokens or secrets (`S-20`).

### Out of scope
- SQLite audit log persistence (`T-16` — emit structured warning hook/callback that `T-16` wires).

### Test plan
- Unit tests in `internal/sessions/login_test.go` with fake `Runtime` and `clients.Store`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
