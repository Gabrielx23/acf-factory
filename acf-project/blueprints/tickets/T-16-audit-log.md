## T-16: Append-only SQLite audit log

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `audit` (`[[audit]]` in `acf-project/kb/language/audit.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `cmd/factory/`, `internal/sessions/`, `internal/gitbroker/`

### Guardrails
- Decision records: `[[ADR-004-go-backend-sqlite]]`
- Domain terms: `Session`, `Client`, `Git broker`, `Status flip`, `Snapshot`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `SQLite State & Audit DB`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement the append-only SQLite audit log in `internal/audit` stored in `<data-dir>/factory.db` using pure-Go SQLite (`modernc.org/sqlite`), recording session starts, stops, broker decisions, ACF status flips, snapshot restores, and shared-account warnings. Expose read-only query APIs and a read-only UI Audit view with secret scrubbing.

### Definition of Done
- [ ] `internal/audit` opens/migrates `<data-dir>/factory.db` (`WAL` mode, `0600` file permissions) with an `audit_events` table (`id`, `ts`, `kind`, `client_id`, `session_id`, `actor`, `summary`, `details_json`) and SQLite triggers/application invariants preventing `UPDATE` and `DELETE` on `audit_events`.
- [ ] Provides `Append(ctx, Event)` and `Query(ctx, Filter)` (by `client_id`, `kind`, `limit`, `before_id`), plus secret-scrubbing so tokens, API keys, or `Authorization` headers are never persisted (`S-20`).
- [ ] Exposes read-only HTTP `GET /api/audit` (token/`Origin`/`Host` protected) and a read-only Audit table component/panel in `ui/` (no edit or delete controls).
- [ ] Unit tests (`internal/audit/audit_test.go`) verify append, filtered query, SQLite-level `UPDATE`/`DELETE` refusal, and secret scrubbing.
- [ ] Stay under 400 changed lines in `internal/audit`; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Dependency manifest (`go.mod`) update for `modernc.org/sqlite` is pre-approved for BP-1 run.
- Bounded context purity: `internal/audit` is append-only; no UI edit/delete endpoints.

### Out of scope
- Full Overview/Client/Settings screens (`T-18`).

### Test plan
- Unit tests in `internal/audit/audit_test.go` using `t.TempDir()`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
