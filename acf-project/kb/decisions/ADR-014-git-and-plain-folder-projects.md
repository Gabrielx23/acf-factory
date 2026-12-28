---
id: ADR-014
type: decision
context: sessions
status: Accepted
approver: Gabriel
tags: [adr, sessions, snapshots, git-broker]
links: ["[[sessions]]", "[[clients]]", "[[audit]]", "[[ADR-013-local-verification-and-push-gate]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-014: Support both git repositories and plain-folder projects via private snapshots

## Context
Not every client project is a git repository. Users still need session isolation, diffs for blind review, pipeline/review invalidation when files change, and safe undo—without the factory injecting hidden `.git` directories into a client's folder.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Support both git repositories and plain local folders as client projects. For plain-folder projects:
1. Run sessions directly in the project folder (no worktrees; enforce at most one writing session per folder, while allowing read-only review sessions).
2. Never create git files inside the folder. Instead, take snapshots at session start and ticket completion into a private history in the factory's own data folder (never inside the project and never mounted into a session, `S-25`), excluding generated/heavy folders (`node_modules`, build output, profile exclude list) and files over the profile size limit (reporting what was skipped).
3. Compute blind-review diffs from start snapshot to done snapshot (flagging files edited on the host outside the session), tie pipeline and review verdicts to the snapshot, and support one-click restore to the session's start snapshot from the UI (logged in the audit log).
4. Disable the git broker for plain folders (ticket finishes on green pipeline + approved review). If the folder is later initialized as a git repo, automatically switch to worktrees and the git broker while keeping historical snapshots readable.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Requiring `git init` on every plain folder: mutates the client's directory structure unexpectedly and pollutes non-git projects.
- Omitting diffs and undo for non-git projects: breaks blind review, snapshot-bound verification, and safe recovery.

## Consequences
- Consistent ACF workflow across both git and non-git projects without surprising side effects inside client folders.
- Snapshot history stays isolated outside container reach (`S-25`) and provides reliable undo.
- Transitioning a plain folder to a git repo later is seamless.
Related: `[[sessions]]`, `[[clients]]`, `[[audit]]`, `[[ADR-013-local-verification-and-push-gate]]`, `[[c2-acf-factory]]`
