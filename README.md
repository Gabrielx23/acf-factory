# ACF Factory

[![Version: 0.0.1](https://img.shields.io/badge/Version-0.0.1-FFD600?style=flat-square&labelColor=111111)](VERSION)
[![Status: Work in Progress](https://img.shields.io/badge/Status-Work_in_Progress-FFD600?style=flat-square&labelColor=111111)](#)
[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-FFD600?style=flat-square&labelColor=111111)](LICENSE)
[![Go 1.26](https://img.shields.io/badge/Go-1.26-FFD600?style=flat-square&logo=go&logoColor=white&labelColor=111111)](go.mod)
[![Bundled ACF v0.2.5](https://img.shields.io/badge/ACF-v0.2.5-FFD600?style=flat-square&labelColor=111111)](https://github.com/Gabrielx23/agentic-coding-framework)

A local, self-hosted cockpit for running agentic coding sessions in isolated containers. It ships as a single Go binary with an embedded web UI (`127.0.0.1:7337`) and the [Agentic Coding Framework (ACF)](https://github.com/Gabrielx23/agentic-coding-framework) bundled inside.

> [!NOTE]
> **Work in progress (`v0.0.1`).** There is no release yet. APIs, configuration formats, and container layouts may change as development continues.

You point it at one folder per client, authenticate each client into its own container volume, and run sessions side by side without letting one client's agent touch another client's files, credentials, secrets, network, or your host Docker socket.

## Support

### Systems

| Platform | Icon | Status | Notes |
| --- | --- | --- | --- |
| **macOS** (Apple Silicon, `arm64`) | ![macOS](https://img.shields.io/badge/macOS-Supported-111111?style=flat-square&logo=apple&logoColor=white) | Supported | Docker Desktop required (Colima and OrbStack are refused) |
| **Linux** (`x86_64` / `arm64`) | ![Linux](https://img.shields.io/badge/Linux-Planned-555555?style=flat-square&logo=linux&logoColor=white) | Planned | Docker Engine & rootless Podman runtime code is in place; hardening and verification are scheduled for Phase 2 |
| **Windows** | ![Windows](https://img.shields.io/badge/Windows-Planned-555555?style=flat-square&logo=windows11&logoColor=white) | Planned | Not supported yet |

### Harnesses

| Harness | Icon | Status | Notes |
| --- | --- | --- | --- |
| **Claude Code** (`claude`) | ![Claude Code](https://img.shields.io/badge/Claude_Code-Supported-111111?style=flat-square&logo=anthropic&logoColor=white) | Supported | Runs inside isolated non-root session containers |
| **Antigravity CLI** (`agy`) | ![Antigravity CLI](https://img.shields.io/badge/Antigravity_CLI-Supported-111111?style=flat-square&logo=google&logoColor=white) | Supported | Runs inside isolated non-root session containers (requires glibc base image) |
| **Codex** (`codex`) | ![Codex](https://img.shields.io/badge/Codex-Planned-555555?style=flat-square&logo=openai&logoColor=white) | Planned | Not supported yet |
| **Cursor** (`cursor`) | ![Cursor](https://img.shields.io/badge/Cursor-Planned-555555?style=flat-square&logo=cursor&logoColor=white) | Planned | Not supported yet |

## Install

Run this single command:

```sh
curl -fsSL https://raw.githubusercontent.com/Gabrielx23/acf-factory/main/install.sh | bash
```

You do not need Go, Node.js, or npm installed locally. The installer checks your environment, builds the embedded web UI and static `factory` binary inside Docker, extracts them to `~/.acf-factory/`, creates `~/.acf-factory/data` (mode `0700`), adds a wrapper at `~/.local/bin/factory`, and builds the local egress proxy (`acf-factory-egress:local`) and harness (`acf-factory-harness:local`) images.

### Installing from a local checkout

```sh
git clone https://github.com/Gabrielx23/acf-factory.git
cd acf-factory
./install.sh
```

### Useful installer flags

| Flag | Purpose |
| --- | --- |
| `--check-only` | Run preflight dependency checks without installing anything |
| `--skip-images` | Rebuild only the `factory` binary (useful when images are already built) |
| `--dir PATH` | Install binary and default `data/` directory somewhere other than `~/.acf-factory` |
| `--bin-dir PATH` | Place the `factory` PATH wrapper somewhere other than `~/.local/bin` |
| `--no-bin-link` | Skip creating the PATH wrapper |
| `--ref REF` | Clone a specific branch or tag when installing remotely |
| `--start` | Start `factory serve` immediately after installation finishes |

## Requirements

- **macOS on Apple Silicon** (M-series), **16 GB RAM** minimum
- **Docker Desktop** running with at least **8 GB RAM** allocated (Colima and OrbStack are refused)
- **git** on the host (used by the host-side Git broker and for remote installs)

## Usage

Start the factory server:

```sh
factory serve
```

It binds strictly to `127.0.0.1:7337`, generates or reuses a per-install auth token in `<data-dir>/auth.token` (`0600`), prints the authenticated URL, and opens it in your default browser. Pass `--no-open` (or set `ACF_FACTORY_NO_OPEN=1`) to suppress opening the browser.

Typical workflow:

1. **Create a client** under **Projects & Repos**. Pick the client root folder with **BROWSE…**, pick a default harness, and optionally expand **Advanced Configuration** to select specific repos/subfolders, tweak the outbound `host:port` allowlist, set resource limits, or attach per-session service containers (e.g., Postgres/MySQL).
2. **Authenticate the harness** by clicking **Trigger harness login**. Credentials stay inside that client's isolated Docker volume — never copied from your host home directory.
3. **Start a session** from **Sessions** or **Projects & Repos**. You get up to 4 split terminal panes (responsive down to 2 on tablet and 1 on mobile), 10,000-line scrollback replay, and `Cmd+K` / `Ctrl+K` command mode (`F` focus mode, `1`/`2`/`4` layout, `[`/`]` cycle panes, `Esc` cancel).
4. **Approve remote Git / GitHub actions** from **Overview**. Containers never hold your SSH keys or GitHub tokens; `git` and `gh` wrappers forward remote commands to the host-side broker for approval and policy checks.
5. **Manage ACF artifacts** in **Knowledge**, **Decisions**, **Blueprints**, and **Pipelines**.

## How it works

Each session runs inside a hardened, ephemeral container with a non-root user, read-only root filesystem, dropped Linux capabilities (`ALL`), `no-new-privileges`, memory/CPU/PID limits, and only a single client root bind-mounted at `/work`.

- **No direct internet:** Each client gets an internal Docker network (`acf-net-<id>`) with IPv6 disabled. The only way out is the shared egress proxy (`acf-factory-egress`), which resolves DNS proxy-side and enforces per-client `host:port` allowlists. Blocked requests are logged and surfaced in the UI.
- **No host credentials in containers:** Remote `git` and `gh` commands go through the host-side Git broker (`internal/gitbroker`). On macOS Docker Desktop, traffic is tunneled through the egress proxy to a token-authenticated loopback listener; on Linux, it uses a per-session Unix socket.
- **Per-client isolation:** Harness logins, caches, and overlays live in separate named volumes per client. Optional secrets are pulled from the OS secret store (macOS Keychain) only at session start.
- **Local-only control plane:** The HTTP API and terminal WebSockets bind to loopback only and require both the per-install auth token (HttpOnly `SameSite=Strict` cookie or Bearer token) and matching `Host`/`Origin` headers.
- **Bundled ACF:** The backend embeds ACF `v0.2.5`, reads `acf/CONTRACT.md`, tracks knowledge/decisions/blueprints/pipelines, and records an append-only audit log in SQLite (`<data-dir>/factory.db`).

### Architecture

```mermaid
flowchart LR
  User["Browser UI (React + xterm.js)"] -->|"127.0.0.1 HTTP / WS\n(token + Origin check)"| Factory["Factory Backend\n(Go single binary)"]
  Factory --> DB["SQLite\n(state + audit log)"]
  Factory --> Secrets["OS Secret Store\n(macOS Keychain)"]
  Factory --> Broker["Host Git Broker\n(git / gh, hooks off)"]
  Broker --> Remotes["Git Remotes & GitHub"]
  Factory -->|"Docker Engine API"| Session["Session Container\n(non-root, RO root, 0 caps)\n/work + login volume"]
  Session -->|"acf-net-<client>\n(internal only)"| Egress["Shared Egress Proxy\n(host:port allowlist + DNS)"]
  Egress --> Ext["Allowed External Hosts"]
  Egress -.->|"macOS broker tunnel"| Broker
  Session --> Services["Optional Service Containers\n(Postgres / MySQL / Compose)"]
```

## Optional: running Factory itself in Docker

A hardened Compose setup with a filtering Docker socket proxy (`cmd/factory-socket-proxy`) lives in [deploy/docker-compose.yml](deploy/docker-compose.yml). The socket proxy mounts `/var/run/docker.sock` and restricts API calls to labeled, non-privileged resources within configured client roots.

## Development

```sh
# Go tests and vet
go vet ./...
go test ./...

# UI lint, typecheck, tests, and build (embedded into the Go binary via ui/embed.go)
cd ui
npm ci
npm run lint
npm run typecheck
npm test -- --run
npm run build

# Run all local checks together
./acf-project/local-checks.sh
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for contribution guidelines and [SECURITY.md](SECURITY.md) for reporting vulnerabilities.

## License

ACF Factory is licensed under the [Apache License, Version 2.0](LICENSE).

The bundled Agentic Coding Framework files under `acf/` and `internal/acf/bundle/acf/` are derived from the [Agentic Coding Framework](https://github.com/Gabrielx23/agentic-coding-framework) by Gabriel Slawski (CC BY 4.0).
