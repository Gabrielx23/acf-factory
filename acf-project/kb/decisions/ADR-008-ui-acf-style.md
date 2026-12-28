---
id: ADR-008
type: decision
context: ui
status: Accepted
approver: Gabriel
tags: [adr, ui, design]
links: ["[[ui]]", "[[ADR-012-react-ts-vite-ui]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-008: UI follows ACF's flat yellow-and-ink visual style

## Context
The factory is ACF's visual cockpit and must make client identity, focus state, and pending human decisions immediately unmistakable across multi-client terminal panes while maintaining strong visual continuity with ACF's brand and high accessibility.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `acf-project/kb/raw/processed/mockups/mockup-01-overview.html`, `person: Gabriel`

## Decision
Adopt ACF's flat yellow-and-ink visual language across all screens and panes: signal yellow (`#FFD600`), ink (`#111111`), olive (`#7A6300` / `#6B5600`), paper (`#FFFFFF` / `#F5F3EA`), and muted (`#6B6A63`); 0 px square corners, 2 px ink box borders, 1 px table hairlines, and zero gradients or shadows. Use Inter (900 uppercase titles, 400–500 body) and JetBrains Mono (labels, ids, paths, buttons, terminals). Limit motion to 120–160 ms colour changes respecting reduced motion. Enforce >= 4.5:1 contrast, 44 px targets, visible yellow focus outlines, and status badges that always carry a word (never colour alone). Use yellow for the active nav item, primary button, focused pane outline, and the single item per region needing user attention.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Generic dark-mode developer dashboards or component-library themes: blurs ACF brand identity and adds unnecessary styling abstraction.
- Colour-only status indicators: fails accessibility and increases risk of misreading blocked/warning states.

## Consequences
- High-contrast, low-clutter cockpit where client boundaries and waiting-on-you items stand out immediately.
- Matches the standalone phase 1 HTML mockups (`acf-project/kb/raw/processed/mockups/`).
- Implemented with plain CSS variables and no CSS framework (`ADR-012`).
Related: `[[ui]]`, `[[ADR-012-react-ts-vite-ui]]`, `[[c2-acf-factory]]`
