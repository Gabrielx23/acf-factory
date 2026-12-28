---
id: c1-acf-factory
type: architecture
level: c1
context: acf-factory
status: confirmed
approver: Gabriel
tags: [architecture, c1, acf-factory]
links: ["[[c2-acf-factory]]", "[[clients]]", "[[sessions]]", "[[runtime]]", "[[egress]]", "[[git-broker]]", "[[acf]]", "[[ui]]"]
updated: 2026-12-21
---

# ACF Factory – C1 system context

```mermaid
C4Context
  title ACF Factory – C1 system context
  Person(dev, "Developer", "Manages clients, runs isolated agent sessions, approves git writes, and confirms ACF knowledge and ADRs")
  System(factory, "ACF Factory", "Local Go + React web app orchestrating isolated per-session agent containers, egress allowlisting, git brokering, and ACF workflows")
  System_Ext(engine, "Container Engine", "Docker Desktop (macOS arm64), Docker Engine or Podman (Linux x86_64/arm64) via Docker Engine API")
  System_Ext(harnesses, "Harness APIs", "Claude Code and Antigravity model APIs reached through per-client allowlists")
  System_Ext(git_remotes, "Git Remotes & GitHub", "Remote git repositories and GitHub APIs reached only from the host via the git broker")
  System_Ext(deps, "Package Registries & Dependencies", "Allowlisted registries, host services (Postgres/Redis), and external test databases or queues")
  System_Ext(secrets, "OS Secret Store", "macOS Keychain or Linux secret service holding per-client secrets and harness API keys")
  System_Ext(client_fs, "Client Folders & ACF Files", "Per-client host root directories containing git repos or plain folders and plain-file ACF knowledge bases")

  Rel(dev, factory, "Operates sessions, ACF screens, and approvals", "HTTPS/HTTP + WebSocket on 127.0.0.1")
  Rel(factory, engine, "Builds images, manages volumes/networks, runs ephemeral containers", "Docker Engine API")
  Rel(factory, harnesses, "Forwards allowlisted harness traffic from sessions", "HTTPS via egress proxy")
  Rel(factory, git_remotes, "Executes approved remote git and gh commands with per-client credentials", "SSH / HTTPS (host-only)")
  Rel(factory, deps, "Forwards allowlisted HTTP(S) and plain TCP dependencies", "Egress proxy")
  Rel(factory, secrets, "Reads per-client secrets at session start", "Keychain / Secret Service API")
  Rel(factory, client_fs, "Mounts single client root into sessions; reads/flips ACF files under contract", "Local FS / Host git (hooks off)")
```

## Evidence
- `factory`, `dev`, `engine`, `harnesses`, `git_remotes`, `deps`, `secrets`, `client_fs`: `acf-project/kb/raw/processed/software-factory-plan.md`, `acf-project/kb/raw/processed/mockups/mockup-06-architecture.html`, `person: Gabriel`
