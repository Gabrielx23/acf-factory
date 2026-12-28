---
id: ADR-011
type: decision
context: acf
status: Accepted
approver: Gabriel
tags: [adr, acf, contract]
links: ["[[acf]]", "[[ui]]", "[[audit]]", "[[ADR-009-public-repo-apache2]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-011: Bundled pinned ACF with versioned file contract and two-tier actions

## Context
The factory must make ACF effortless to use (Knowledge, Decisions, Blueprints, Pipelines and reviews, Waiting-on-you screens with buttons) while keeping ACF plain Markdown files inside each repository and avoiding tight coupling or shadow databases that drift from repo state.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Ship a pinned ACF version inside the factory and include all ACF screens in phase 1. Install ACF into client repos that lack it (and upgrade only when requested) by running ACF's own `install.sh` and `configure` inside a session container, never on the host. Read ACF files directly from the repository—never keeping a shadow copy—governed by a versioned `acf/CONTRACT.md` keyed by `acf/VERSION` that defines readable paths, frontmatter fields, statuses, and the narrow set of writable fields. Read older ACF versions using their matching contract; show newer unknown versions read-only with a warning. Split UI actions into two tiers:
1. Direct single-field **status flips** written by the factory only for contract-allowed fields (accept/reject/supersede ADR, confirm language term), committed through normal git flow and logged in the audit log (`S-23`).
2. Anything requiring thinking runs as an agent session with an ACF skill (grill-me, probe, kb-ingest, session-sync, blind-review, kickoff, devcontainer setup).
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Storing KB notes, ADRs, or blueprints in the factory's SQLite database: breaks git-native ownership and standalone ACF usage.
- Running `install.sh` directly on the host or parsing ACF files without a versioned contract: risks host execution and silent corruption across ACF upgrades.

## Consequences
- ACF remains 100% standalone and plain-file-based; every status flip is a clean, auditable diff in the repo.
- Requires two upstream additions in the ACF repo (`A-01`: `acf/CONTRACT.md`, `A-02`: `grill-me` skill).
- Concurrent on-disk edits before a status flip are detected, refused, and reloaded; malformed files are listed without crashing screens.
Related: `[[acf]]`, `[[ui]]`, `[[audit]]`, `[[ADR-009-public-repo-apache2]]`, `[[c2-acf-factory]]`
