## T-35: Local blind review orchestration

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `acf` (`[[acf]]` in `acf-project/kb/language/acf.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-007-phase1-harnesses]]`, `[[ADR-013-local-verification-and-push-gate]]`
- Domain terms: `Harness`, `Session`, `Snapshot`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `State & Audit DB`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Launch a fresh read-only blind-review session on the same worktree/snapshot using the opposite harness (or the same harness explicitly marked `same-family`), record verdict and findings tied to `ref_id`, and support sending findings to the builder session.

### Definition of Done
- [ ] Refuses to launch blind review unless `ref_id` has a green local pipeline (`T-34`).
- [ ] Selects opposite harness (`claude` <-> `agy`) when both login volumes exist on the profile, otherwise uses the available harness marked `family_mode: "same-family"`.
- [ ] Always starts the review session with `ReadOnly: true` and passes the ticket, diff (git or snapshot), and test summary.
- [ ] Persists `blind_reviews` (`APPROVE`, `REQUEST CHANGES`, `NEEDS HUMAN REVIEW`, findings, `family_mode`, `ref_id`) in SQLite and supports recording `sent_to_builder_at` / forwarding findings.

### Constraints
- Never reuse the builder session for blind review.

### Out of scope
- GitHub PR review webhooks.

### Test plan
- Unit tests in `internal/acf/pipeline_review_metrics_test.go`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
