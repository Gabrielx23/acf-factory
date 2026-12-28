---
id: lang-acf
type: language
context: acf
status: confirmed
approver: Gabriel
tags: [language, acf]
links: ["[[c1-acf-factory]]", "[[c2-acf-factory]]", "[[audit]]", "[[ADR-011-bundled-acf-contract]]", "[[ADR-013-local-verification-and-push-gate]]"]
updated: 2026-12-21
---

# ACF ubiquitous language

## Context boundaries
- **Owns:** Bundled/pinned ACF release, installing and upgrading ACF inside client session containers (never on the host), reading repo ACF files through `acf/CONTRACT.md`, executing contract-allowed status flips, launching ACF skill sessions, and orchestrating local pipeline, local blind review, and local metrics runs.
- **Must never:** Write any ACF field not explicitly permitted by the versioned contract, modify files outside a repo's ACF folders (`S-23`), or maintain its own shadow copy of ACF content.

## Contract

- **Definition:** `acf/CONTRACT.md` inside the ACF framework: the versioned specification (keyed by `acf/VERSION`) defining the exact file paths, YAML frontmatter fields, and status values the factory may read, plus the narrow set of fields the factory may write.
- **Rules and states:** A repo on an older ACF version is read using that version's contract; a repo on a newer ACF version than the factory knows is displayed read-only with a warning and all status flips are disabled. Malformed frontmatter or unknown statuses are listed as unreadable with their file paths without crashing the UI. Shared KBs in a separate repo or submodule inside the client root are supported with cross-repo link resolution.
- **Not to be confused with:** An API schema between the frontend and backend.
- **Prohibited synonyms:** internal parser schema, ACF fork.
- **Related:** `[[c2-acf-factory]]`, `[[ADR-011-bundled-acf-contract]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed

## Status flip

- **Definition:** A single-field file change written directly by the factory under the versioned `[[acf#Contract|Contract]]`—such as accepting, rejecting, or superseding an ADR or confirming a language term—as opposed to reasoning tasks, which always run as an agent skill session.
- **Rules and states:** Produces a normal file edit inside the client repo (visible in git and committed through the normal flow) and is logged in the `[[audit#Audit log|Audit log]]`. Refused and logged if targeting a path outside the repo's ACF folders, another client's repo, a path traversal (`../`), a non-contract field (`S-23`), or a file modified on disk since the screen loaded (screen reloads and asks again). Anything requiring judgement (grill-me, probe, kb-ingest, session-sync, blind-review, kickoff, devcontainer setup) runs as a session with the corresponding ACF skill.
- **Not to be confused with:** An ACF skill run (which spawns a container session).
- **Prohibited synonyms:** auto-edit, silent mutation.
- **Related:** `[[acf#Contract|Contract]]`, `[[audit#Audit log|Audit log]]`, `[[ADR-011-bundled-acf-contract]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed
