## T-31: Blueprints screen

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `ui` (`[[ui]]` in `acf-project/kb/language/ui.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-008-ui-acf-style]]`, `[[ADR-011-bundled-acf-contract]]`, `[[ADR-012-react-ts-vite-ui]]`
- Domain terms: `Session`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Web UI`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Build the Blueprints screen displaying blueprints and tickets grouped by state (with repo, write scope, model, and budget), Start ticket in worktree, Kickoff new blueprint, and recent skill-run results.

### Definition of Done
- [ ] Lists parsed blueprints and tickets by state with repo, bounded context / write scope, model, and budget.
- [ ] `START TICKET` creates a worktree for git repos (or uses folder directly for plain folders), starts a session, and navigates to Sessions.
- [ ] `KICKOFF NEW BLUEPRINT` launches the `kickoff` skill session and displays recent skill-run results for the initiating screen.

### Constraints
- Follow ACF flat yellow-and-ink design tokens and >= 44 px hit targets.

### Out of scope
- Editing blueprint files directly in the UI.

### Test plan
- Vitest tests in `ui/src/components/AcfScreens.test.tsx`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
