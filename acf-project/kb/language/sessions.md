---
id: lang-sessions
type: language
context: sessions
status: confirmed
approver: Gabriel
tags: [language, sessions]
links: ["[[c1-acf-factory]]", "[[c2-acf-factory]]", "[[ADR-001-session-containers]]", "[[ADR-007-phase1-harnesses]]", "[[ADR-014-git-and-plain-folder-projects]]"]
updated: 2026-12-21
---

# Sessions ubiquitous language

## Context boundaries
- **Owns:** Session lifecycle (create, attach, stop, remove), git worktree management per ticket, plain-folder snapshot lifecycle and undo, and concurrency enforcement.
- **Must never:** Call the container engine directly (must go through `[[runtime]]`).

## Session

- **Definition:** One harness run in one throwaway, hardened container for one client and one ticket (or skill task), created on start and removed on close.
- **Rules and states:** Mounts only the client root at `/work` (working directory set to the ticket's worktree or plain folder), the client's login volume, and per-client cache/platform-built overlay volumes. Runs as non-root with all capabilities dropped, `no-new-privileges`, read-only root filesystem, small `/tmp`, and memory (2 GB default), CPU, and PID caps. Only one writing session may run on a worktree or plain folder at a time; review sessions mount read-only. Stopping removes the container while preserving code on disk and client volumes. If the engine or factory crashes/restarts, orphaned containers are cleaned up by label and sessions are marked lost with one-click restart.
- **Not to be confused with:** `[[clients#Client|Client]]` or `[[runtime#Service container|Service container]]`.
- **Prohibited synonyms:** VM, persistent container, sandbox-pool.
- **Related:** `[[c2-acf-factory]]`, `[[ADR-001-session-containers]]`, `[[terminals#Terminal stream|Terminal stream]]`, `[[audit#Audit log|Audit log]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed

## Harness

- **Definition:** The agent CLI executed inside a session container: Claude Code (`claude`) or Antigravity CLI (`agy`) in phase 1.
- **Rules and states:** Pinned inside the factory container layer; cannot self-update inside a session (blocked by read-only root and allowlist). Login state persists only in the client's named `[[runtime#Login volume|Login volume]]` (`CLAUDE_CONFIG_DIR` for Claude Code; `~/.gemini` holding `antigravity-cli/` for Antigravity). Blind review uses the opposite harness from the builder when both are logged in; if only one harness is logged in, blind review runs in a fresh session and is marked `same-family`.
- **Not to be confused with:** The factory backend or an LLM API provider directly.
- **Prohibited synonyms:** agent-runtime, IDE.
- **Related:** `[[runtime#Login volume|Login volume]]`, `[[ADR-007-phase1-harnesses]]`, `[[ADR-013-local-verification-and-push-gate]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed

## Snapshot

- **Definition:** A saved state of a plain-folder (non-git) project stored in the factory's private history outside the project, serving the role of a commit for diffs, verification results, and undo.
- **Rules and states:** Taken at session start and when a ticket is marked done; never stored inside the project folder and never mounted into a session (`S-25`). Skips generated/heavy folders (`node_modules`, build outputs, profile exclude list) and files exceeding the profile's size limit (reporting skipped files). Pipeline results and blind-review verdicts bind to a specific snapshot; any subsequent file change invalidates them. Host edits during a session appear in the diff and are flagged on the review screen. Restoring to a start snapshot reverts changed/deleted files, removes added files, and is logged in the audit log. If the folder later becomes a git repo, the factory switches to worktrees and the git broker while keeping old snapshots readable.
- **Not to be confused with:** A git commit or a container filesystem snapshot/image.
- **Prohibited synonyms:** backup, git stash, checkpoint-repo.
- **Related:** `[[ADR-014-git-and-plain-folder-projects]]`, `[[audit#Audit log|Audit log]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed
