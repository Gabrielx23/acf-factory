---
id: ADR-012
type: decision
context: ui
status: Accepted
approver: Gabriel
tags: [adr, ui, frontend, terminals]
links: ["[[ui]]", "[[terminals]]", "[[ADR-004-go-backend-sqlite]]", "[[ADR-008-ui-acf-style]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-012: React, TypeScript, Vite, xterm.js, and plain CSS variables embedded in Go

## Context
The factory UI replaces a desktop terminal multiplexer with interactive multi-pane terminals (up to 4 split panes, responsive down to mobile/narrow viewports, under 30 ms keystroke echo) alongside rich ACF management screens, and must be maintainable long-term while shipping inside a single Go binary.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Build the UI in React with TypeScript and Vite, chosen for long-term support and maintainability. Use `xterm.js` with WebGL for terminal rendering (true colour, wide characters, mouse, bracketed paste, links). Express the ACF style tokens (`ADR-008`) as plain CSS variables with no CSS framework. Embed the compiled static UI bundle directly into the Go binary (`ADR-004`).
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- CSS frameworks (e.g., Tailwind, component kits): unnecessary dependency weight when the flat ACF token system is small and exact.
- Serving a separate frontend runtime process: breaks single-binary simplicity and increases memory footprint.

## Consequences
- Long-lived, widely understood frontend stack with strict TypeScript checking and zero runtime CSS framework overhead.
- Single-command startup (`factory serve`) serves both API and UI from one binary on `127.0.0.1`.
- UI remains a thin client holding no authoritative state that the backend does not own.
Related: `[[ui]]`, `[[terminals]]`, `[[ADR-004-go-backend-sqlite]]`, `[[ADR-008-ui-acf-style]]`, `[[c2-acf-factory]]`
