---
id: c2-acf-factory
type: architecture
level: c2
context: acf-factory
status: confirmed
approver: Gabriel
tags: [architecture, c2, acf-factory]
links: ["[[c1-acf-factory]]", "[[clients]]", "[[sessions]]", "[[runtime]]", "[[egress]]", "[[git-broker]]", "[[terminals]]", "[[audit]]", "[[ui]]", "[[acf]]", "[[ADR-001-session-containers]]", "[[ADR-002-egress-proxy]]", "[[ADR-004-go-backend-sqlite]]", "[[ADR-005-git-broker]]", "[[ADR-010-devcontainer-images]]", "[[ADR-011-bundled-acf-contract]]", "[[ADR-012-react-ts-vite-ui]]", "[[ADR-015-glibc-devcontainer-base-images]]", "[[ADR-019-macos-git-broker-egress-tunnel]]"]
updated: 2026-12-27
---

# ACF Factory – C2 containers

```mermaid
C4Container
  title ACF Factory – C2 containers
  Person(dev, "Developer", "Uses browser UI for terminals, approvals, and ACF screens")
  System_Ext(engine, "Container Engine", "Docker Desktop / Docker Engine / Podman (Docker Engine API)")
  System_Ext(git_remotes, "Git Remotes & GitHub", "Remote repos and GitHub API")
  System_Ext(ext_allow, "Allowlisted Hosts & Dependencies", "Harness APIs, registries, host/external DBs and queues")
  System_Ext(secrets, "OS Secret Store", "macOS Keychain / Linux secret service")
  System_Ext(client_fs, "Client Root Folders", "Per-client git repos or plain folders + ACF files")

  System_Boundary(b, "ACF Factory") {
    Container(web_ui, "Factory Web UI", "React, TypeScript, Vite, xterm.js (WebGL)", "Embedded SPA: Overview, Sessions (up to 4 panes), Client, Knowledge, Decisions, Blueprints, Pipelines & Reviews, Settings")
    Container(backend, "Factory Backend", "Go single binary (127.0.0.1)", "Owns Clients, Sessions, Runtime, Git Broker, Terminals (10k scrollback), Audit, ACF contract reader/status flips, and bundled devcontainer CLI")
    ContainerDb(sqlite, "State & Audit DB", "SQLite", "Factory state, pipeline/review records, and append-only audit log")
    ContainerDb(snapshots, "Private Snapshot Store", "Local factory data dir", "Non-git project snapshots for diffs, results, and undo (never mounted in sessions)")
    Container(proxy, "Shared Egress Proxy", "Lightweight Go container (cmd/factory-egress)", "Sole exit attached to outbound bridge + each client's internal network (acf-net-<id>); one dedicated listener per client enforcing host:port allowlists and proxy-side DNS resolution")
    Container(socket_proxy, "Docker Socket Proxy (optional, T-17)", "Hardened Go container (cmd/factory-socket-proxy)", "Optional filtering HTTP reverse proxy over /var/run/docker.sock when running Factory in Docker Compose; mounts client roots and dedicated broker socket dir :ro, allowlists managed endpoints (including GET /networks and bodyless POST /images/create pulls), refuses privileged/root/out-of-root mounts and unlabelled resources")
    Container(session, "Ephemeral Session Container", "glibc devcontainer image + factory layer (non-root, RO root, 0 caps)", "Runs Claude Code or Antigravity CLI, git/gh wrappers, localhost forwarder; mounts only one client root and per-client login/cache/overlay volumes")
    Container(svc, "Service Containers / Compose Stack", "Per-session containers on private network", "Optional Postgres/MySQL or project compose services reachable only by their owning session")
  }

  Rel(dev, web_ui, "Uses cockpit and interactive terminals", "127.0.0.1 HTTP + WebSocket (token + Origin check)")
  Rel(web_ui, backend, "Calls API and per-session terminal WebSockets", "127.0.0.1 HTTP/WS")
  Rel(backend, sqlite, "Reads state and appends audit records", "SQLite")
  Rel(backend, snapshots, "Captures and restores plain-folder snapshots", "Local FS")
  Rel(backend, secrets, "Fetches per-client secrets at session start", "OS secret API")
  Rel(backend, client_fs, "Manages worktrees, reads/flips ACF files under contract, runs host git/gh (hooks off)", "Local FS")
  Rel(backend, git_remotes, "Executes approved git/gh requests via Git Broker", "SSH / HTTPS")
  Rel(backend, engine, "Builds devcontainer images, creates per-client volumes and internal networks (acf-net-<id>), manages proxy and session containers, attaches TTYs", "Docker Engine API (direct or via socket_proxy)")
  Rel(backend, socket_proxy, "Optional filtered Docker API when Factory runs in Docker Compose (T-17)", "Internal Docker network TCP:2375")
  Rel(socket_proxy, engine, "Forwards only allowlisted, hardened, managed requests", "Unix socket (/var/run/docker.sock)")
  Rel(socket_proxy, client_fs, "Resolves symlinks for bind-mount root validation", "Bind mount (:ro)")
  Rel(backend, proxy, "Configures per-client allowlists and dedicated listeners; reads blocked-host events", "Internal control Unix socket / API")
  Rel(session, backend, "Sends remote git/gh and compose restart requests", "Per-session Unix socket + token (Linux)")
  Rel(proxy, backend, "Forwards macOS Docker Desktop git-broker CONNECT tunnels to allowlisted loopback port (ADR-019)", "127.0.0.1:<ephemeral> + per-session Bearer token")
  Rel(session, proxy, "Routes outbound HTTP(S) and plain TCP via client's dedicated listener; proxy resolves DNS", "Per-client internal network (acf-net-<id>, Internal, IPv6 off)")
  Rel(session, svc, "Connects to session databases/queues by service name", "Session private network")
  Rel(session, client_fs, "Reads/writes single client root mounted at /work", "Bind mount (client root only)")
  Rel(proxy, ext_allow, "Forwards allowlisted host:port traffic after proxy-side DNS resolution", "HTTP(S) / TCP (outbound bridge)")
```

## Bounded context mapping inside `Factory Backend`
- `[[clients]]`: Client profiles, client root validation, allowlists, git approval policy.
- `[[sessions]]`: Session lifecycle, git worktrees per ticket, plain-folder snapshots, concurrency locks.
- `[[runtime]]`: Engine discovery, Docker Engine API, devcontainer image builds/cache, per-client login/cache/overlay volumes, per-client internal networks (`acf-net-<id>`), service containers.
- `[[egress]]`: Shared egress proxy (`internal/egress`, `cmd/factory-egress`) with dedicated per-client listeners, fail-closed allowlist validation, proxy-side DNS resolution, and blocked-host reporting.
- `[[git-broker]]`: Host-side remote `git`/`gh` and compose restart/rebuild execution, approval and push gates.
- `[[terminals]]`: TTY attachment, WebSocket streaming, 10,000-line scrollback, resize, throttling.
- `[[audit]]`: Append-only SQLite audit log.
- `[[acf]]`: Bundled ACF install/upgrade (inside containers), `acf/CONTRACT.md` reader, status flips, skill runs, local pipeline/blind review/metrics orchestration.
- `[[ui]]`: Embedded React + TypeScript + Vite SPA in ACF yellow-and-ink style.

## Evidence
- `web_ui`, `backend`, `sqlite`, `snapshots`, `proxy`, `session`, `svc`, and external systems: `acf-project/kb/raw/processed/software-factory-plan.md`, `acf-project/kb/raw/processed/mockups/mockup-06-architecture.html`, `person: Gabriel`
- `proxy` containerised deployment (`cmd/factory-egress`, one dedicated listener per client, internal control socket, outbound bridge + `acf-net-<id>` internal networks) and `session` `glibc` base requirement: `acf-project/blueprints/tickets/T-05-per-client-resources.md`, `acf-project/blueprints/tickets/T-06-egress-proxy.md`, `cmd/factory-helper/main.go`, `[[ADR-015-glibc-devcontainer-base-images]]`, `person: Gabriel (2026-12-22)`
- Optional `socket_proxy` (`cmd/factory-socket-proxy`, `deploy/docker-compose.yml`, `container/factory/Dockerfile`): `acf-project/blueprints/tickets/T-17-factory-in-docker.md`, `internal/runtime/socket_proxy.go`, `person: Gabriel (2026-12-26)`
- macOS Docker Desktop egress-tunneled loopback git broker (`EnableLoopbackTCP`, `POST /v1/sessions/{id}/exec`, `factory-helper` `CONNECT host.acf.internal:<port>`): `[[ADR-019-macos-git-broker-egress-tunnel]]`, `internal/gitbroker/broker.go`, `cmd/factory-helper/main.go`, `person: Gabriel (2026-12-27)`
