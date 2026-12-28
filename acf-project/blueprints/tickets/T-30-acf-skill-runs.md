## T-30: Launch ACF skills as fixed-task sessions

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `acf` (`[[acf]]` in `acf-project/kb/language/acf.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-011-bundled-acf-contract]]`
- Domain terms: `Contract`, `Status flip`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `State & Audit DB`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Persist and launch allowlisted ACF skills (`grill-me`, `probe`, `kb-ingest`, `session-sync`, `blind-review`, `kickoff`, `configure`, `decision-record`, `architecture-view`, `build-from-spec`) as fixed-task sessions in the target repo and surface results back to the initiating screen.

### Definition of Done
- [ ] Persists `skill_runs` in SQLite (`factory.db`) with initiating screen, skill name, target path, session id, status, and result summary.
- [ ] Validates skill names against the contract allowlist and target paths within the client root before launching via `SessionRunner`.
- [ ] Unit tests cover allowlist enforcement, SQLite persistence, result updates, and session launch arguments for both `claude` and `agy`.

### Constraints
- Never execute skill reasoning on the host; always run inside a client session container.

### Out of scope
- Arbitrary shell command execution.

### Test plan
- Unit tests in `internal/acf/skills_test.go`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
