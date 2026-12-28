## T-29b: Decisions screen

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md) (split from `T-29` for single bounded context)
- Bounded context: `ui` (`[[ui]]` in `acf-project/kb/language/ui.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-008-ui-acf-style]]`, `[[ADR-011-bundled-acf-contract]]`, `[[ADR-012-react-ts-vite-ui]]`
- Domain terms: `Status flip`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Web UI`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Build the Decisions screen listing every ADR with status badge and date, safe rendered preview, audited Accept/Reject/Supersede actions with stale-file reload handling, and Grill me / New decision record skill launches.

### Definition of Done
- [ ] Lists ADRs with status word badges and dates; renders Context, Decision, Alternatives rejected, and Consequences via `SafeMarkdown` (`S-24`).
- [ ] Supports `ACCEPT`, `REJECT`, and `SUPERSEDE` (with target ADR input) sending `expected_hash`, showing reload-and-confirm banner on 409 conflict, and disabling flips in read-only mode.
- [ ] Provides `GRILL ME` (launching `grill-me` skill session on the selected ADR) and `NEW DECISION RECORD` buttons.
- [ ] Unit tests cover rendering, flip actions, 409 conflict reload, read-only disabled state, and Grill me trigger.

### Constraints
- Split cleanly from `T-29a` (`acf`).

### Out of scope
- Backend status-flip validation (`T-29a`).

### Test plan
- Vitest tests in `ui/src/components/AcfScreens.test.tsx`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
