## T-28: Knowledge screen and safe note rendering

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `ui` (`[[ui]]` in `acf-project/kb/language/ui.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-008-ui-acf-style]]`, `[[ADR-011-bundled-acf-contract]]`, `[[ADR-012-react-ts-vite-ui]]`
- Domain terms: `Contract`, `Status flip`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Web UI`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Build the Knowledge screen showing the KB index, language terms, C1/C2 views, raw inbox, session-sync drafts, broken links, and unreadable files, with safe text-only note rendering (`S-24`) and Confirm/Probe/Ingest actions.

### Definition of Done
- [ ] `SafeMarkdown.tsx` renders Markdown notes with zero `dangerouslySetInnerHTML`/`innerHTML`, blocks `javascript:`/`data:` URLs, renders raw HTML/`<script>` as literal text (`S-24`), and supports clickable `[[wikilinks]]`.
- [ ] `KnowledgeScreen.tsx` displays client/repo picker, ACF version + Install/Upgrade trigger, read-only warning banner for unknown versions, index, terms with status, C1/C2 views, raw inbox, session-sync drafts, broken links, and unreadable files.
- [ ] Provides `CONFIRM TERM`, `PROBE TERM`, and `INGEST` actions plus live fingerprint refresh.
- [ ] Follows ACF flat yellow-and-ink tokens (`tokens.css`), text badges on every status, >= 4.5:1 contrast, and >= 44 px targets.

### Constraints
- No CSS framework; no `dangerouslySetInnerHTML`.

### Out of scope
- Decisions (`T-29b`), Blueprints (`T-31`), and Pipelines (`T-32`).

### Test plan
- Vitest tests in `ui/src/components/SafeMarkdown.test.tsx` and `ui/src/components/AcfScreens.test.tsx`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
