---
id: lang-clients
type: language
context: clients
status: confirmed
approver: Gabriel
tags: [language, clients]
links: ["[[c1-acf-factory]]", "[[c2-acf-factory]]", "[[ADR-001-session-containers]]", "[[ADR-002-egress-proxy]]", "[[ADR-005-git-broker]]", "[[ADR-014-git-and-plain-folder-projects]]"]
updated: 2026-12-21
---

# Clients ubiquitous language

## Context boundaries
- **Owns:** Client profiles, client roots, allowlists, per-client dependency declarations, secret references, and git approval policy.
- **Must never:** Start containers itself.

## Client

- **Definition:** A customer whose work must never mix with another's; the unit of isolation in the factory.
- **Rules and states:** Identified by an immutable client id (volumes and networks retain the id even if the client is renamed). Deleting a client removes the profile, while volumes remain until "delete client data" is explicitly confirmed.
- **Not to be confused with:** `[[sessions#Session|Session]]` (an ephemeral execution inside a client's isolation boundary) or a single repository/project (a client may own multiple projects).
- **Prohibited synonyms:** workspace, tenant-group.
- **Related:** `[[c2-acf-factory]]`, `[[ADR-001-session-containers]]`, `[[ADR-002-egress-proxy]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed

## Client root

- **Definition:** The one host folder containing all of a client's projects (git repos or plain folders); the only host path a session may mount (at `/work`).
- **Rules and states:** Profile save must reject any root that is the user's home folder, `/`, a symlink, contains `.ssh`, or is identical to, nested inside, or surrounding another client's root. If moved, renamed, or on an unmounted disk, the profile is marked broken and no sessions may start.
- **Not to be confused with:** A worktree inside a repo or the factory's own data folder (which is never mounted into a session).
- **Prohibited synonyms:** home directory, host mount.
- **Related:** `[[sessions#Session|Session]]`, `[[git-broker#Git broker|Git broker]]`, `[[ADR-001-session-containers]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed

## Client profile

- **Definition:** One small configuration file per client in the factory's data folder holding everything needed to start a session: immutable client id, client root, projects (git repos or plain folders), default harness, login volume names, memory/CPU/PID caps, dependencies and secret names, git approval policy, and egress allowlist.
- **Rules and states:** First start for a client creates its volumes, internal network, and proxy rule; subsequent starts only create containers. Secrets themselves are never written into the profile (they live in macOS Keychain or Linux secret service). A profile may enable auto-approval for ticket-branch pushes (fast-forward and logging still apply; PRs and comments still require approval) and may optionally turn off the blind-review requirement on the push gate (the local pipeline requirement always stays).
- **Not to be confused with:** `[[runtime#Dev container file|Dev container file]]` (per-repo environment build spec).
- **Prohibited synonyms:** project config, session config.
- **Related:** `[[c2-acf-factory]]`, `[[ADR-005-git-broker]]`, `[[ADR-013-local-verification-and-push-gate]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed

## Allowlist

- **Definition:** The per-client list of hostnames and ports (`host:port`) that a client's sessions may reach through the egress proxy; everything else is refused.
- **Rules and states:** Cannot be empty (rejected on save). Defaults to the harness's API hosts and the package registries required by the client's stack, plus any explicitly declared project dependencies (host services, outside databases/queues). GitHub must never be placed on the allowlist for session git access (remote git and `gh` go through the git broker). Blocked hosts appear in the session pane with an option to add to that client.
- **Not to be confused with:** Container firewall rules inside the session (sessions hold no network capabilities and cannot alter egress rules).
- **Prohibited synonyms:** blocklist, denylist, global whitelist.
- **Related:** `[[egress#Egress proxy|Egress proxy]]`, `[[ADR-002-egress-proxy]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed
