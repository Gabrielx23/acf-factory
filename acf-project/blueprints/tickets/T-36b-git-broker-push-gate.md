## T-36b: Git broker verification push gate

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md) (split from `T-36` for single bounded context)
- Bounded context: `git-broker` (`[[git-broker]]` in `acf-project/kb/language/git-broker.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-005-git-broker]]`, `[[ADR-013-local-verification-and-push-gate]]`
- Domain terms: `Git broker`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Enforce the commit-bound verification push gate inside `internal/gitbroker`: refuse ticket-branch pushes unless the exact commit has a green local pipeline and, when enabled in the client profile, a blind-review `APPROVE`.

### Definition of Done
- [ ] Adds `PushGateChecker` / `PushGateStatus` to `internal/gitbroker/broker.go` and `RequireBlindReview` to `SessionSpec`.
- [ ] Checks the push gate in both `validateGitPush` and `Approve` (TOCTOU-safe), optionally running `PrePushPipeline` when no green pipeline exists yet for `localOID`.
- [ ] Always refuses push if `!gate.PipelinePassed` (even when `AutoApproveTicketPush == true` or `RequireBlindReview == false`), and refuses if `RequireBlindReview && !gate.ReviewApproved`.
- [ ] Exposes `PipelinePassed`, `ReviewVerdict`, and `ReviewFamilyMode` on `WriteRequest` and logs every refusal to `audit.Store`.
- [ ] Unit tests cover pass, auto-approve blocked by missing pipeline, review-disabled profile, missing/rejected review, commit change invalidation, TOCTOU re-check, and `same-family` metadata.

### Constraints
- Security-gated (`ACF_CHARTER.md`): approved by Gabriel (2026-12-26).

### Out of scope
- Local metrics script execution (`T-36a`).

### Test plan
- Unit tests in `internal/gitbroker/push_gate_test.go`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
