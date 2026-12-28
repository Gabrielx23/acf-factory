---
id: ADR-007
type: decision
context: sessions
status: Accepted
approver: Gabriel
tags: [adr, sessions, harnesses]
links: ["[[sessions]]", "[[runtime]]", "[[ADR-013-local-verification-and-push-gate]]", "[[c1-acf-factory]]"]
updated: 2026-12-21
---

# ADR-007: Phase 1 harnesses are Claude Code and Antigravity CLI

## Context
ACF requires cross-family blind review (a different model family/harness reviews what the builder wrote) and phase 1 must keep container image layering, login-volume paths, and security test coverage focused.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Support exactly two agent harnesses in phase 1: **Claude Code** (`claude`, login volume mounted at `CLAUDE_CONFIG_DIR`) and **Antigravity CLI** (`agy`, login volume mounted at `~/.gemini`, holding `antigravity-cli/`). Pin harness versions in the factory image layer and store each client's harness login in a dedicated named login volume (with optional API keys in the OS secret store). Defer additional harnesses to later phases.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Supporting a broad matrix of agent CLIs in phase 1: multiplies image maintenance, login-flow integration, terminal rendering edge cases, and security test runs.
- Supporting only one harness: prevents cross-family blind review out of the box.

## Consequences
- Two distinct model-family harnesses are available immediately for local cross-family blind review (`ADR-013`).
- Both harnesses are covered by the full automated security test suite (`S-01`–`S-25`) at the exit gate.
- Additional harnesses can be added in later phases using the same login-volume and thin-layer pattern.
Related: `[[sessions]]`, `[[runtime]]`, `[[ADR-013-local-verification-and-push-gate]]`, `[[c1-acf-factory]]`
