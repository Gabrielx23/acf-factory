## T-27: Versioned ACF contract reader

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `acf` (`[[acf]]` in `acf-project/kb/language/acf.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-011-bundled-acf-contract]]`
- Domain terms: `Contract`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Parse `acf/CONTRACT.md` into a versioned `ContractSpec` and read repository ACF files directly from disk without a shadow copy, supporting both `acf-project/kb/` and standalone `kb/` layouts.

### Definition of Done
- [ ] Parses `acf/CONTRACT.md` machine-readable YAML block into `ContractSpec` keyed by `acf/VERSION` (`0.2.4`, `0.2.5`).
- [ ] Marks newer unknown ACF versions `ReadOnly: true` with a clear warning and disables status flips.
- [ ] Reads `INDEX.md`, `language/*.md`, `decisions/ADR-*.md` (with SHA-256 content hash), `architecture/c1-*.md`/`c2-*.md`, `raw/*` inbox, `session-sync` drafts, `blueprints/`, `tickets/`, `metrics.md`, and `retrospectives/*.md`.
- [ ] Resolves intra-repo and cross-repo `[[wikilinks]]` inside the client root and reports broken links.
- [ ] Lists malformed frontmatter or unknown statuses in `UnreadableFiles` without crashing; provides lightweight `RepoFingerprint` for live refresh.
- [ ] Unit tests parse `examples/billing-service`, `examples/subscription-service`, and `acf-factory` itself.

### Constraints
- No shadow copy in SQLite.
- Reject path traversal (`..`) and symlinks escaping the client root (`S-23`).

### Out of scope
- Writing status flips (covered by `T-29a`).

### Test plan
- Unit tests in `internal/acf/contract_reader_test.go`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
