---
id: ADR-016
type: decision
context: audit
status: Accepted
approver: Gabriel
tags: [adr, audit, sqlite, builds]
links: ["[[audit]]", "[[ADR-004-go-backend-sqlite]]", "[[ADR-006-supported-platforms]]", "[[c2-acf-factory]]"]
updated: 2026-12-26
---

# ADR-016: Use pure-Go `modernc.org/sqlite` for CGO-free single-binary builds

## Context
`ADR-004` mandates a single Go binary with SQLite for factory state and the append-only audit log across macOS Apple Silicon and Linux (`amd64` and `arm64`). `bp-1-phase1.md` noted the CGO vs pure-Go SQLite trade-off as a technical risk for `T-16`.
Evidence: `acf-project/blueprints/bp-1-phase1.md`, `go.mod`, `internal/audit/audit.go`, `internal/sessions/recovery.go`

## Decision
Use `modernc.org/sqlite` (pure-Go SQLite translation) with `CGO_ENABLED=0` so `factory` compiles as a single static binary across `darwin/arm64`, `linux/amd64`, and `linux/arm64` without requiring a C cross-compiler or system `libsqlite3`. Configure WAL mode, `busy_timeout=5000`, and `MaxOpenConns(1)` for safe single-writer access.
Evidence: `go.mod` (`modernc.org/sqlite v1.64.0`), `container/factory/Dockerfile` (`CGO_ENABLED=0`)

## Alternatives rejected
- CGO `mattn/go-sqlite3`: requires platform-specific C toolchains and dynamic libc linkage, breaking `FROM scratch` / `alpine` static builds.

## Consequences
- Zero CGO dependencies for local builds, cross-compilation, and container builds (`T-16`, `T-17`).
- Slightly larger binary size and modestly higher write latency compared to native C SQLite, acceptable for local single-user factory state and audit volume.
Related: `[[audit]]`, `[[ADR-004-go-backend-sqlite]]`, `[[ADR-006-supported-platforms]]`, `[[c2-acf-factory]]`
