## T-32: Pipelines and reviews screen

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `ui` (`[[ui]]` in `acf-project/kb/language/ui.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-008-ui-acf-style]]`, `[[ADR-012-react-ts-vite-ui]]`, `[[ADR-013-local-verification-and-push-gate]]`, `[[ADR-014-git-and-plain-folder-projects]]`
- Domain terms: `Snapshot`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Web UI`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Build the Pipelines and Reviews screen displaying local pipeline steps/logs, blind review verdicts/findings (`same-family` vs cross-harness), SVG metrics chart, history, retrospectives, and plain-folder snapshot controls.

### Definition of Done
- [ ] Displays `RUN LOCAL PIPELINE`, per-step status badges and expandable logs, and alert when `acf-project/local-checks.sh` is missing.
- [ ] Displays `START BLIND REVIEW`, verdict/findings list, `same-family` indicator when applicable, and `SEND TO BUILDER` button.
- [ ] Renders SVG metrics chart using ACF style tokens, `RECORD LOCAL METRICS`, history rows, and retrospectives.
- [ ] Displays plain-folder Snapshots list, diff viewer, and `RESTORE START SNAPSHOT` button with confirmation.

### Constraints
- No external charting library; pure SVG styled with `tokens.css`.

### Out of scope
- Cloud CI integration.

### Test plan
- Vitest tests in `ui/src/components/AcfScreens.test.tsx`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
