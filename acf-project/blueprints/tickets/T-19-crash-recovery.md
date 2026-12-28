## T-19: Crash and engine-restart recovery

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `sessions` (`[[sessions]]` in `acf-project/kb/language/sessions.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/sessions/`, `internal/runtime/session.go`, `internal/audit/`

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-004-go-backend-sqlite]]`
- Domain terms: `Session`, `Engine`, `Client root`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `SQLite State & Audit DB`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement crash and engine-restart recovery in `internal/sessions` (with SQLite session state persistence) so factory restarts find and remove orphaned `acf.factory.managed=true` session containers by label. Mark interrupted sessions as `lost` while preserving all work on disk and offering one-click session restart.

### Definition of Done
- [ ] Persists active/lost/stopped session metadata in SQLite (`sessions` table in `<data-dir>/factory.db`) so state survives factory restarts.
- [ ] On startup (`Manager.Recover(ctx)`), lists factory-managed session containers (`acf.factory.managed=true`, `acf.factory.kind=session`) via `Runtime`, removes orphaned containers (preserving named volumes and `/work` files), and marks previously `running` sessions whose containers are gone/stopped as `lost`.
- [ ] Provides `Manager.RestartLost(ctx, sessionID)` to start a fresh session container on the same client, harness, and worktree/folder with one click, and records recovery/restart events in the audit log.
- [ ] Unit tests (`internal/sessions/recovery_test.go`) verify orphan container cleanup, `lost` status transition, work-on-disk preservation, and one-click restart.
- [ ] Stay under 400 changed lines; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Bounded context purity: `internal/sessions` calls `Runtime` interface, never Docker Engine directly.

### Out of scope
- Plain-folder snapshot restore (`T-37`).

### Test plan
- Unit tests in `internal/sessions/recovery_test.go` with fake `Runtime` and temp SQLite DB.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
