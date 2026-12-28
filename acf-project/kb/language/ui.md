---
id: lang-ui
type: language
context: ui
status: confirmed
approver: Gabriel
tags: [language, ui]
links: ["[[c1-acf-factory]]", "[[c2-acf-factory]]", "[[terminals]]", "[[acf]]", "[[ADR-008-ui-acf-style]]", "[[ADR-012-react-ts-vite-ui]]"]
updated: 2026-12-21
---

# UI ubiquitous language

## Context boundaries
- **Owns:** All browser screens and terminal panes (Overview, Sessions, Client, Knowledge, Decisions, Blueprints, Pipelines and reviews, Settings) built in React + TypeScript + Vite with `xterm.js` and ACF plain CSS variable tokens, embedded in the Go binary.
- **Must never:** Hold authoritative state that the backend does not have, execute untrusted HTML/script from KB notes (`S-24`), or introduce a CSS framework / gradients / shadows / rounded corners.

## ACF style tokens

- **Definition:** The flat yellow-and-ink visual system expressed as plain CSS variables (`--acf-yellow`, `--acf-ink`, `--acf-olive`, `--acf-olive-dark`, `--acf-paper`, `--acf-paper-2`, `--acf-muted`) with 0 px corners, 2 px ink borders, Inter + JetBrains Mono typography, and accessible status badges that always carry a word.
- **Rules and states:** Yellow (`#FFD600`) highlights the active nav item, primary action, and the single item per region needing user attention; focused terminal pane gets a yellow outline; each pane frame shows client name, client colour, harness, and ticket. Responsive breakpoints: >= 1280 px (sidebar + up to 4 split panes), 768–1279 px (icon sidebar + 2 panes), < 768 px (1 pane + session list). Meets >= 4.5:1 text contrast, 44 px hit targets, and `prefers-reduced-motion` (120–160 ms colour-only transitions).
- **Not to be confused with:** Third-party UI component themes or CSS frameworks.
- **Prohibited synonyms:** dark-mode theme, Tailwind tokens.
- **Related:** `[[ADR-008-ui-acf-style]]`, `[[ADR-012-react-ts-vite-ui]]`, `[[c2-acf-factory]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `acf-project/kb/raw/processed/mockups/mockup-01-overview.html`, `person: Gabriel`
- **Status:** confirmed

## Waiting-on-you inbox

- **Definition:** The cross-client Overview queue surfacing every pending human decision across all clients: proposed ADRs, unconfirmed language terms, blind-review findings, raw KB files awaiting ingest, git broker write approvals, blocked hosts, and broken profiles.
- **Rules and states:** Each item links directly to its owning screen or inline approval action so nothing requiring human signoff is buried in files.
- **Not to be confused with:** The per-repo `acf-project/kb/raw/` inbox (which is only one input to Waiting-on-you).
- **Prohibited synonyms:** notification bell, alert spam.
- **Related:** `[[acf#Status flip|Status flip]]`, `[[git-broker#Git broker|Git broker]]`, `[[c2-acf-factory]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `acf-project/kb/raw/processed/mockups/mockup-01-overview.html`, `person: Gabriel`
- **Status:** confirmed
