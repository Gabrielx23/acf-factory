---
id: ADR-005
type: decision
context: git-broker
status: Accepted
approver: Gabriel
tags: [adr, git-broker, security]
links: ["[[git-broker]]", "[[clients]]", "[[audit]]", "[[ADR-013-local-verification-and-push-gate]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-005: Host-side git broker with no git credentials in sessions

## Context
Agents need standard `git` and `gh` commands to fetch, push ticket branches, and open or comment on pull requests, but placing SSH keys, GitHub tokens, or GitHub on the session egress allowlist would let a compromised session push to protected branches, merge PRs, or access other clients' repositories.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Keep all git and GitHub credentials on the host and never expose them (nor GitHub on the egress allowlist) to session containers. Place thin `git` and `gh` wrappers first on `PATH` inside the session image: local git commands run locally inside the container, while remote git commands (`push`, `fetch`, `pull`, `clone`, `ls-remote`) and all `gh` commands route over a per-session Unix socket (with a per-session token) to the host-side git broker. The broker enforces client-root scope, ticket-branch-only fast-forward pushes (never `main`, protected branches, or force-pushes), an explicit `gh` allowlist (merge is never available), and runs host `git`/`gh` with hooks, `core.fsmonitor`, `core.sshCommand`, and filters disabled using the client's SSH alias or `GH_CONFIG_DIR`. Reads run immediately; writes wait for UI approval with a diff summary unless the client profile explicitly auto-approves ticket-branch pushes (PRs and comments always wait for approval). Every action is written to the audit log.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Mounting `~/.ssh`, forwarding `ssh-agent`, or injecting GitHub tokens into containers: exposes host/multi-client git credentials to compromised sessions.
- Allowing direct GitHub access through the egress proxy: prevents per-branch, fast-forward, and human-approval enforcement.

## Consequences
- Agents use normal `git` and `gh` commands without workflow friction while host credentials stay off-limits (`S-14`, `S-15`, `S-16`).
- Hostile repos cannot execute arbitrary code on the host via git hooks or config.
- Git broker code is security-critical and permission-gated in `acf-project/ACF_CHARTER.md`.
Related: `[[git-broker]]`, `[[clients]]`, `[[audit]]`, `[[ADR-013-local-verification-and-push-gate]]`, `[[c2-acf-factory]]`
