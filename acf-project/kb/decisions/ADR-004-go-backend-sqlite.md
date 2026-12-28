---
id: ADR-004
type: decision
context: runtime
status: Accepted
approver: Gabriel
tags: [adr, architecture, backend, audit]
links: ["[[terminals]]", "[[audit]]", "[[ADR-012-react-ts-vite-ui]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-004: Single Go binary backend with SQLite serving a local web app

## Context
The factory must stay under 250 MB RAM (together with the egress proxy), run natively on macOS arm64 and Linux x86_64/arm64, hold persistent container TTY streams across browser reloads, and store local state and an append-only audit log with minimal dependencies.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Build the factory backend in Go as a single binary (`factory serve`) serving a local web app bound strictly to `127.0.0.1`, with the compiled React/TypeScript UI embedded in the binary. Persist factory state and the append-only audit log in SQLite. Ship as a local web app with no desktop wrapper (no Electron/Tauri).
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Desktop wrapper (e.g., Electron): adds heavy memory overhead against the 250 MB footprint budget and duplicates browser functionality.
- External database server for factory state: adds operational complexity when SQLite suffices for local single-user state and append-only audit logs.

## Consequences
- Low memory footprint, single-binary distribution, and straightforward cross-platform compilation for macOS arm64 and Linux x86_64/arm64.
- Closing or reloading the browser never stops running sessions because the Go backend owns the container TTY streams and 10,000-line scrollback buffers.
- Local web API must enforce `127.0.0.1` binding, per-install auth token, and `Origin`/`Host` validation (`S-13`).
Related: `[[terminals]]`, `[[audit]]`, `[[ADR-012-react-ts-vite-ui]]`, `[[c2-acf-factory]]`
