---
id: ADR-001
type: decision
context: sessions
status: Accepted
approver: Gabriel
tags: [adr, sessions, runtime, security]
links: ["[[sessions]]", "[[clients]]", "[[runtime]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-001: One throwaway hardened container per session

## Context
Running coding agents for multiple clients on one developer machine risks cross-client file, secret, or credential leakage if an agent is compromised or misdirected. Start time must stay under 2 s (with image built) and memory overhead must fit comfortably on a 16 GB machine.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Run every agent session in its own hardened, throwaway container created on start and removed on close. Only the client's code on disk (mounted at `/work`) and the client's named volumes (login, package caches, platform-built folder overlays) outlive the container. Containers run as non-root with all capabilities dropped, `no-new-privileges`, a read-only root filesystem, a small `/tmp`, and per-profile memory (2 GB default), CPU, and PID caps. Never mount the host home folder, `~/.ssh`, host harness configs, other clients' roots, or the Docker socket.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Running agents directly on the host: fails cross-client isolation; a compromised agent can read `~/.ssh`, other clients' folders, and host harness configs.
- Long-lived or shared containers across sessions/clients: leaks state between tickets or clients and weakens containment.
- Stronger isolation levels (e.g., microVMs): deferred past phase 1 to keep startup under 2 s and footprint under 250 MB on 16 GB machines.

## Consequences
- Compromise of one session cannot access another client's files, login volumes, or host credentials (`S-01`–`S-11`).
- Harness self-updates and writes outside `/work` or mounted volumes fail on the read-only root; versions advance cleanly via image rebuilds.
- Uncommitted work remains intact on disk in the worktree/folder when a session stops or crashes, while orphaned containers are cleaned up by label.
Related: `[[sessions]]`, `[[runtime]]`, `[[c2-acf-factory]]`
