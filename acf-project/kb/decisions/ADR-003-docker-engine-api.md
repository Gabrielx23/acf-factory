---
id: ADR-003
type: decision
context: runtime
status: Accepted
approver: Gabriel
tags: [adr, runtime, platforms]
links: ["[[runtime]]", "[[ADR-006-supported-platforms]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-003: Docker Engine API only; Docker Desktop on macOS, Docker Engine or Podman on Linux

## Context
Supporting multiple container runtimes and macOS VM wrappers (like Colima or OrbStack) increases discovery edge cases, socket behaviour differences, and test matrix cost during phase 1.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Speak only the Docker Engine API. Support Docker Desktop (`desktop-linux` context, `~/.docker/run/docker.sock`) on macOS Apple Silicon, and Docker Engine (rootful or rootless) or Podman (Docker-compatible socket) on Linux (`x86_64` and `arm64`). Discover the engine in order: factory setting, `DOCKER_HOST`, active Docker context, then known socket. Do not support Colima (or OrbStack) in phase 1; if another engine is active on macOS, refuse to use it and name Docker Desktop's context explicitly.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Supporting Colima or OrbStack in phase 1: excluded to keep engine discovery, mount semantics, and the exit-gate test matrix focused and reliable.
- Shelling out to engine-specific CLIs instead of the Docker Engine API: harder to test with fake sockets and less uniform across Docker Engine and Podman.

## Consequences
- One API client covers all three supported engines and can be unit-tested with fake sockets (`T-02`).
- Only the `runtime` bounded context communicates with the container engine.
- Fail-closed behaviour prevents silent fallback to untested macOS container VMs.
Related: `[[runtime]]`, `[[ADR-006-supported-platforms]]`, `[[c2-acf-factory]]`
