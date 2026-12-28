---
id: ADR-020
type: decision
context: runtime
status: Accepted
approver: Gabriel
tags: [adr, platforms, scope, macos, linux]
links: ["[[runtime]]", "[[clients]]", "[[egress]]", "[[git-broker]]", "[[ADR-005-git-broker]]", "[[ADR-006-supported-platforms]]", "[[ADR-017-os-cli-secret-store]]", "[[ADR-019-macos-git-broker-egress-tunnel]]", "[[c1-acf-factory]]", "[[c2-acf-factory]]"]
updated: 2026-12-27
---

# ADR-020: Scope Phase 1 official support to macOS Apple Silicon (Docker Desktop) only

## Context
All Phase 1 Exit Gates (Gates 1–7, including `S-01`–`S-25` for `claude` and `agy`, speed/RAM targets, Node+SQLite, Java+Postgres+Redis, ACF screens and ADR status flips, and end-to-end git and plain-folder ticket flows) passed on macOS Apple Silicon (`arm64`) with Docker Desktop (`acf-project/blueprints/bp-1-phase1.md`, 2026-12-27).

Linux (`x86_64` and `arm64`, Docker Engine rootful/rootless and rootless Podman) cannot be genuinely verified from a macOS Docker Desktop host and requires native Linux hardening and live verification.
Evidence: `acf-project/blueprints/bp-1-phase1.md`, `acf-project/blueprints/bp-2-linux-hardening.md`, `person: Gabriel (2026-12-27)`

## Decision
- Narrow Phase 1 official platform support to **macOS on Apple Silicon (`arm64`) with Docker Desktop** (16 GB RAM minimum; no Colima/OrbStack, no Windows). Upon acceptance, this supersedes the Linux Phase 1 platform requirement in `[[ADR-006-supported-platforms]]`.
- **Retain all existing Linux and Podman code** in the repository (`internal/runtime/engine.go`, `internal/runtime/resources.go`, `internal/runtime/session.go`, `internal/clients/secrets.go`, `internal/gitbroker/broker.go`, `deploy/docker-compose.yml`, container Dockerfiles, and security tests). Do not remove or strip Linux support from the codebase.
- Defer Linux (`x86_64` and `arm64`, rootful/rootless Docker Engine and rootless Podman) hardening and exit-gate verification to Blueprint **BP-2** (`acf-project/blueprints/bp-2-linux-hardening.md`), to be executed directly on native Linux hosts.
Evidence: `person: Gabriel (2026-12-27)`, `acf-project/blueprints/bp-2-linux-hardening.md`

## Alternatives rejected
- Keeping Linux as a blocking Phase 1 exit gate while developing on macOS: blocks Phase 1 completion without a native Linux Docker Engine / rootless Podman test host.
- Removing existing Linux/Podman code from the repository: discards already-built, cross-compiling (`GOOS=linux GOARCH=amd64/arm64`) engine discovery, Unix-socket git broker (`[[ADR-005-git-broker]]`), and `secret-tool` (`[[ADR-017-os-cli-secret-store]]`) scaffolding needed for BP-2.
- Relying on Docker Desktop for Mac Linux VM emulation as a substitute for Linux exit-gate verification: does not exercise native Linux Docker Engine or rootless Podman user namespaces, host-gateway routing, Unix socket UID permissions, or `secret-tool`/D-Bus behavior.

## Consequences
- Phase 1 (`BP-1`) can close on macOS Apple Silicon (Docker Desktop) once accepted and once `acf-project/ACF_CHARTER.md`, `acf-project/blueprints/bp-1-phase1.md`, and `[[ADR-006-supported-platforms]]` are updated with Gabriel's approval.
- Linux (`x86_64` and `arm64`) remains unverified and officially unsupported until `BP-2` (`acf-project/blueprints/bp-2-linux-hardening.md`) completes on real Linux Docker Engine and rootless Podman hosts.
- Existing Linux code continues to compile (`GOOS=linux GOARCH=amd64/arm64 go build ./...`) and remains guarded by unit tests, ready for `BP-2` hardening without rework.
Related: `[[runtime]]`, `[[clients]]`, `[[egress]]`, `[[git-broker]]`, `[[ADR-005-git-broker]]`, `[[ADR-006-supported-platforms]]`, `[[ADR-017-os-cli-secret-store]]`, `[[ADR-019-macos-git-broker-egress-tunnel]]`, `[[c1-acf-factory]]`, `[[c2-acf-factory]]`
