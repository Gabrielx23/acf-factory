---
id: lang-audit
type: language
context: audit
status: confirmed
approver: Gabriel
tags: [language, audit]
links: ["[[c2-acf-factory]]", "[[sessions]]", "[[git-broker]]", "[[acf]]", "[[ADR-004-go-backend-sqlite]]"]
updated: 2026-12-21
---

# Audit ubiquitous language

## Context boundaries
- **Owns:** Append-only SQLite audit log recording session starts and stops, git broker decisions (approvals, auto-approvals, refusals), ACF status flips, plain-folder snapshot restores, and cross-client shared-account warnings.
- **Must never:** Be edited or deleted from the UI, or store secrets, harness tokens, or API keys.

## Audit log

- **Definition:** An append-only record stored in the factory's SQLite database capturing every security-relevant factory event and surfaced read-only in the UI.
- **Rules and states:** Records session creation/stop/recovery, every git broker read/write decision and refusal (`S-15`), every ACF `[[acf#Status flip|Status flip]]` and refusal (`S-23`), plain-folder `[[sessions#Snapshot|Snapshot]]` restores, and any explicit warning accepted when sharing a `[[runtime#Login volume|Login volume]]` across two clients. Never contains client secrets, tokens, or API keys (`S-20`). Cannot be mutated or purged via the UI.
- **Not to be confused with:** Application debug logs or `acf-project/metrics.md` (which tracks per-ticket delivery and review metrics inside each repo).
- **Prohibited synonyms:** event cache, editable history.
- **Related:** `[[c2-acf-factory]]`, `[[git-broker#Git broker|Git broker]]`, `[[ADR-004-go-backend-sqlite]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed
