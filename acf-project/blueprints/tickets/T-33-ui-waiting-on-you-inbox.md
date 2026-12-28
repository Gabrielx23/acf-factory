## T-33: Waiting-on-you inbox on Overview

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `ui` (`[[ui]]` in `acf-project/kb/language/ui.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-008-ui-acf-style]]`, `[[ADR-011-bundled-acf-contract]]`, `[[ADR-013-local-verification-and-push-gate]]`
- Domain terms: `Contract`, `Status flip`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Web UI`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Add an aggregated Waiting-on-you inbox card on Overview combining proposed ADRs, unconfirmed terms, review findings, raw files, pending git writes, blocked hosts, and broken profiles across all clients, with one-click jumps to each target screen.

### Definition of Done
- [ ] `GET /api/inbox` aggregates actionable items across all clients with category, severity, client id, summary, and target screen/item id.
- [ ] `OverviewScreen.tsx` displays the Waiting-on-you inbox with text badges and jump buttons routing directly to the target screen/client.
- [ ] Handles empty, loading, and error states cleanly.

### Constraints
- Reuse existing `acf-card` / `acf-row` / `acf-status-badge` primitives.

### Out of scope
- Desktop push notifications.

### Test plan
- Go unit test in `internal/acf/pipeline_review_metrics_test.go` and Vitest test in `ui/src/components/AcfScreens.test.tsx`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
