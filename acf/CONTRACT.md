# ACF File Contract

This file defines the versioned repository file contract keyed by `acf/VERSION`. External tools (such as `acf-factory`) read ACF files directly from repositories according to this contract, never keeping a shadow copy, and write only the narrow status-flip fields permitted below.

- Unknown newer `acf/VERSION` values MUST be treated as read-only with a warning and all status flips disabled.
- Malformed frontmatter or unknown status values MUST be reported as unreadable with their file path without crashing the reader.
- Any path traversal (`..`), symlink escaping the repository root, target outside the contract's allowed folders, disallowed field, or stale file hash (concurrent on-disk edit) MUST be refused and audited.

## Machine-Readable Contract

```yaml
contract_schema: 1
versions:
  - 0.2.4
  - 0.2.5
readable_paths:
  - acf/VERSION
  - acf/CONTRACT.md
  - acf/skills/*.md
  - acf/scripts/local-pipeline.sh
  - acf/scripts/kb-index.sh
  - acf/scripts/collect-metrics.sh
  - acf-project/ACF_CHARTER.md
  - acf-project/CODING_STANDARDS.md
  - acf-project/local-checks.sh
  - acf-project/metrics.md
  - acf-project/kb/INDEX.md
  - acf-project/kb/language/*.md
  - acf-project/kb/decisions/ADR-*.md
  - acf-project/kb/architecture/c1-*.md
  - acf-project/kb/architecture/c2-*.md
  - acf-project/kb/raw/*
  - acf-project/blueprints/*.md
  - acf-project/blueprints/tickets/*.md
  - acf-project/tickets/*.md
  - acf-project/retrospectives/*.md
  - kb/INDEX.md
  - kb/language/*.md
  - kb/decisions/ADR-*.md
  - kb/architecture/*.md
frontmatter_language:
  fields: [id, type, context, status, approver, tags, links, updated]
  statuses: [confirmed, unconfirmed]
  term_statuses: [confirmed, unconfirmed]
frontmatter_decision:
  fields: [id, type, context, status, approver, tags, links, updated]
  statuses: [Proposed, Accepted, Rejected, Superseded]
  status_prefixes: [Superseded by ]
frontmatter_architecture:
  fields: [id, type, level, context, status, approver, tags, links, updated]
  statuses: [confirmed, unconfirmed]
frontmatter_moc:
  fields: [id, type, status, updated]
  statuses: [generated]
writable_decisions:
  globs:
    - acf-project/kb/decisions/ADR-*.md
    - kb/decisions/ADR-*.md
  fields: [status, approver, updated]
  allowed_statuses: [Accepted, Rejected, Superseded]
  allowed_status_prefixes: [Superseded by ]
writable_language:
  globs:
    - acf-project/kb/language/*.md
    - kb/language/*.md
  fields: [status, approver, updated]
  allowed_statuses: [confirmed]
  term_status_allowed: [confirmed]
```

## Notes

### Readable paths
- Standard projects store project files under `acf-project/` (e.g., `acf-project/kb/language/*.md`).
- Standalone KB example repositories (such as `examples/billing-service` and `examples/subscription-service`) store KB files directly under `kb/`.
- `acf-project/kb/raw/*` excludes `.gitkeep` and `acf-project/kb/raw/processed/*`.

### Frontmatter and status values
- **Language (`type: language`):** `id`, `type`, `context`, `status` (`confirmed` | `unconfirmed`), `approver`, `tags`, `links`, `updated`. Individual terms under `## <TermName>` headings carry `- **Status:** confirmed | unconfirmed`.
- **Decision (`type: decision`):** `id`, `type`, `context`, `status` (`Proposed` | `Accepted` | `Rejected` | `Superseded` | `Superseded by [[ADR-YYY]]`), `approver`, `tags`, `links`, `updated`.
- **Architecture (`type: architecture`):** `id`, `type`, `level` (`c1` | `c2`), `context`, `status` (`confirmed` | `unconfirmed`), `approver`, `tags`, `links`, `updated`.
- **MOC (`type: moc`):** `id`, `type`, `status` (`generated`), `updated`.

### Writable status flips
1. **Decisions (`decisions/ADR-*.md`):** Direct writes may modify only `status` (to `Accepted`, `Rejected`, `Superseded`, or `Superseded by [[ADR-YYY]]`), `approver`, and `updated`.
2. **Language (`language/*.md`):** Direct writes may modify only `status` (to `confirmed`), `approver`, `updated`, and/or `- **Status:** confirmed` under a named `## <TermName>` heading.
3. Everything requiring reasoning (`grill-me`, `probe`, `kb-ingest`, `session-sync`, `blind-review`, `kickoff`, `configure`, `decision-record`, `architecture-view`, `build-from-spec`) runs inside a container session with the corresponding skill.

### Version compatibility
- `0.2.4` and `0.2.5` share this contract schema (`contract_schema: 1`).
- Versions older than `0.2.4` use read-only compatibility fallback unless explicitly added above.
- Versions newer than the reader's pinned `acf/VERSION` are shown read-only with a warning and all status flips disabled.

<!-- Based on the Agentic Coding Framework by Gabriel Slawski (CC BY 4.0) -->
