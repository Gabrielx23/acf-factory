---
id: ADR-009
type: decision
context: acf
status: Accepted
approver: Gabriel
tags: [adr, governance, licence]
links: ["[[acf]]", "[[ADR-011-bundled-acf-contract]]", "[[c1-acf-factory]]"]
updated: 2026-12-21
---

# ADR-009: Separate public repository under Apache 2.0

## Context
The factory ships with a pinned ACF release and interacts with ACF repos, while ACF itself remains a lightweight, zero-dependency framework usable standalone in any repository without the factory.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Host `acf-factory` in its own public repository next to the ACF repository, licensed under Apache 2.0. Changes needed in ACF itself (`acf/CONTRACT.md`, `grill-me` skill) are authored as separate ACF tickets in the ACF repository.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Merging the factory into the ACF repository: would bloat ACF with Go, React, and Docker tooling and couple release cycles.

## Consequences
- ACF stays small, portable, and standalone while `acf-factory` evolves independently under a clear permissive open-source licence.
- Cross-repo compatibility between the factory and ACF is governed explicitly by the versioned `acf/CONTRACT.md` (`ADR-011`).
Related: `[[acf]]`, `[[ADR-011-bundled-acf-contract]]`, `[[c1-acf-factory]]`
