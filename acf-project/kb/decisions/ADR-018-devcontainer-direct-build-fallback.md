---
id: ADR-018
type: decision
context: runtime
status: Accepted
approver: Gabriel
tags: [adr, runtime, devcontainers, builds]
links: ["[[runtime]]", "[[ADR-003-docker-engine-api]]", "[[ADR-010-devcontainer-images]]", "[[c2-acf-factory]]"]
updated: 2026-12-26
---

# ADR-018: Direct Docker Engine API `/build` fallback when `devcontainer` CLI is unavailable

## Context
`ADR-010` specifies building dev container base images with the official Node-based `devcontainer` CLI while `ADR-003` mandates speaking only the Docker Engine API (no `docker` CLI shell-outs). Bundling Node.js + `@devcontainers/cli` inside the single Go binary adds significant footprint risk against the 250 MB RAM target.
Evidence: `acf-project/blueprints/bp-1-phase1.md`, `acf-project/blueprints/tickets/T-23-devcontainer-builds.md`, `internal/runtime/devcontainer.go`, `internal/runtime/build_api.go`

## Decision
Discover the `devcontainer` CLI in order: explicit spec path, `ACF_DEVCONTAINER_CLI`, `<executable-dir>/devcontainer`, then `PATH`. When present, run `devcontainer build` with the sanitized config JSON (never `devcontainer up`). When absent:
- If `devcontainer.json` declares `features`, fail closed with an explicit error requiring the `devcontainer` CLI.
- Otherwise, build both the repo's `Dockerfile` (when specified) and the `T-03` factory layer directly via the Docker Engine HTTP API (`POST /build` with tar streaming and `.dockerignore` filtering, and `GET /images/{tag}/json` for cache inspection), replacing `docker` CLI shell-outs.
Run `postCreateCommand` strictly inside the started session container as its non-root user.
Evidence: `internal/runtime/devcontainer.go`, `internal/runtime/build_api.go`, `internal/runtime/compose.go`

## Alternatives rejected
- Shelling out to `docker build` / `docker image inspect`: violates `ADR-003` and breaks fake-socket testing.
- Silently ignoring `features` when `devcontainer` CLI is absent: would produce broken or incomplete session environments.

## Consequences
- Honours `ADR-003` (Docker Engine API only) for image builds and compose local builds.
- Keeps the Go binary lightweight while still supporting standard `devcontainer.json` repos without features when the CLI is not installed, and failing closed when features are required.
Related: `[[runtime]]`, `[[ADR-003-docker-engine-api]]`, `[[ADR-010-devcontainer-images]]`, `[[c2-acf-factory]]`
