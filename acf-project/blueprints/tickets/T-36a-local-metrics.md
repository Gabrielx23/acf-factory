## T-36a: Local metrics collection

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md) (split from `T-36` for single bounded context)
- Bounded context: `acf` (`[[acf]]` in `acf-project/kb/language/acf.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-013-local-verification-and-push-gate]]`
- Domain terms: `Contract`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Run `acf/scripts/collect-metrics.sh --local` inside a client session container after finished tickets without guessing unreported token/cost values, and expose parsed rows from `acf-project/metrics.md`.

### Definition of Done
- [ ] Invokes `sh acf/scripts/collect-metrics.sh --local` inside the session container via `ExecInSession` (never on host).
- [ ] Passes empty strings for unreported token/cost/budget fields (never guesses numeric values).
- [ ] Parses `acf-project/metrics.md` table rows cleanly for UI charting.

### Constraints
- Split cleanly from `T-36b` (`git-broker`, security-gated).

### Out of scope
- Git broker push gate enforcement (`T-36b`).

### Test plan
- Unit tests in `internal/acf/pipeline_review_metrics_test.go`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
