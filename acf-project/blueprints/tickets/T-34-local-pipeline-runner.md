## T-34: Local pipeline runner inside session containers

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `acf` (`[[acf]]` in `acf-project/kb/language/acf.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-013-local-verification-and-push-gate]]`
- Domain terms: `Session`, `Snapshot`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `State & Audit DB`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Execute `acf/scripts/local-pipeline.sh` strictly inside a client session container (offline from GitHub), persist per-step results and logs in SQLite tied to the commit SHA or snapshot fingerprint, and expose `LatestGreenPipeline`.

### Definition of Done
- [ ] Persists `pipeline_runs` and `pipeline_steps` in SQLite (`factory.db`) keyed by `(client_id, repo_path, ref_id)`.
- [ ] Executes `sh acf/scripts/local-pipeline.sh` inside the session container via `ExecInSession` (never on the host) and parses step outcomes and logs.
- [ ] Detects missing `acf-project/local-checks.sh` and marks `local_checks_missing: true` clearly.
- [ ] Exposes `LatestGreenPipeline(ctx, clientID, repoPath, refID)` returning false when the ref changes or the latest run failed.

### Constraints
- Never execute project checks on the host.

### Out of scope
- GitHub Actions CI integration.

### Test plan
- Unit tests in `internal/acf/pipeline_review_metrics_test.go`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
