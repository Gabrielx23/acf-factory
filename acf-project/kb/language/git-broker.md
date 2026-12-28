---
id: lang-git-broker
type: language
context: git-broker
status: confirmed
approver: Gabriel
tags: [language, git-broker]
links: ["[[c1-acf-factory]]", "[[c2-acf-factory]]", "[[clients]]", "[[audit]]", "[[ADR-005-git-broker]]", "[[ADR-013-local-verification-and-push-gate]]", "[[ADR-019-macos-git-broker-egress-tunnel]]"]
updated: 2026-12-27
---

# Git broker ubiquitous language

## Context boundaries
- **Owns:** Host-side execution of remote `git` and `gh` commands (and compose service restart/rebuild requests) for sessions over per-session Unix sockets (Linux) or egress-tunneled loopback TCP (macOS Docker Desktop, `ADR-019`), request validation, approval gating, push-gate enforcement, and credential isolation per client.
- **Must never:** Run a remote write without user approval (except ticket-branch pushes when the client profile explicitly auto-approves them), allow merging or force-pushes, or touch any repository outside the requesting client's root.

## Git broker

- **Definition:** The host-side service that executes remote `git` and `gh` commands on behalf of a session using that client's host credentials, after validating scope, branch, fast-forward status, push gate, and human approval.
- **Rules and states:** Inside the session, thin `git` and `gh` wrappers sit first on `PATH`: local git commands run locally; `push`, `fetch`, `pull`, `clone`, `ls-remote`, and all `gh` commands go over a per-session Unix socket with a per-session token on Linux, or on macOS Docker Desktop tunnel through the egress proxy to `127.0.0.1:<ephemeral>` (`POST /v1/sessions/{id}/exec` with a 256-bit per-session `Bearer` token; `ADR-019`) (`S-16`). The broker verifies the repo is inside the client root, refuses pushes to `main` or protected branches, enforces fast-forward only, and checks `gh` against a command allowlist (`S-15`). Reads (`fetch`, `pull`, `gh pr view`, `gh pr checks`, `gh run view`) run immediately. Writes (`push`, `gh pr create`, `gh pr comment`) pause for UI approval with a diff summary (ticket-branch pushes may auto-approve per client profile; PRs and comments always require approval; `gh pr merge` is never available). By default, ticket-branch pushes require a green local pipeline and a blind-review `APPROVE` (profile may disable review requirement, never the pipeline requirement). Runs host `git`/`gh` with hooks, `core.fsmonitor`, `core.sshCommand`, and filters disabled (`S-14`), using the client's SSH host alias or `GH_CONFIG_DIR`, and logs every decision to the `[[audit#Audit log|Audit log]]`.
- **Not to be confused with:** Local git inside the session container or the `[[egress#Egress proxy|Egress proxy]]`.
- **Prohibited synonyms:** SSH agent forwarding, credential helper.
- **Related:** `[[clients#Client profile|Client profile]]`, `[[audit#Audit log|Audit log]]`, `[[ADR-005-git-broker]]`, `[[ADR-013-local-verification-and-push-gate]]`, `[[ADR-019-macos-git-broker-egress-tunnel]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed
