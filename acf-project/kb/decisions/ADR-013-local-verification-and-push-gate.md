---
id: ADR-013
type: decision
context: acf
status: Accepted
approver: Gabriel
tags: [adr, acf, verification, git-broker]
links: ["[[acf]]", "[[git-broker]]", "[[sessions]]", "[[ADR-005-git-broker]]", "[[ADR-007-phase1-harnesses]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-013: Local verification, cross-harness blind review, local metrics, and broker push gate

## Context
ACF verification must work completely locally with zero CI or GitHub Actions dependency, and host git runs with hooks disabled (`S-14`), so ACF's standard `pre-push` hook does not fire automatically.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Run all ACF verification locally inside session containers:
1. **Local pipeline:** Execute `acf/scripts/local-pipeline.sh` (with `acf-project/local-checks.sh`) inside the session container on demand from the UI, when a ticket is marked done, and always before a push. Store and display per-step results and logs.
2. **Local blind review:** Once the pipeline is green, launch a fresh read-only review session on the same worktree/snapshot using the opposite harness from the builder (or the same harness explicitly marked `same-family` if only one harness is logged in for the client), running ACF's `blind-review` skill and recording `APPROVE`, `REQUEST CHANGES`, or `NEEDS HUMAN REVIEW` with one-click forwarding of findings to the builder session.
3. **Local metrics:** After each finished ticket, run `acf/scripts/collect-metrics.sh --local` inside the container to append to `acf-project/metrics.md` (leaving token/cost fields empty when unreported, never guessing).
4. **Push gate:** By default, the git broker refuses any ticket-branch push unless the current commit has a green local pipeline and a blind-review `APPROVE`. A client profile may disable the blind-review requirement, but the green pipeline requirement always stays. Any code change after verification invalidates prior results and requires a new run.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Relying on GitHub Actions CI or local `.git/hooks/pre-push`: breaks offline/local-only workflows and conflicts with running host git with hooks disabled for security (`S-14`).
- Reviewing changes in the same session or skipping verification on auto-approved pushes: violates ACF's blind-review rule and weakens quality gates.

## Consequences
- Full ACF build → verify → blind review → metrics → push lifecycle works offline with no CI setup.
- Every push through the git broker is cryptographically tied to verified state for the current commit (or snapshot in plain folders).
- Missing `acf-project/local-checks.sh` degrades transparently (runs KB link check and alerts the user that project checks are missing).
Related: `[[acf]]`, `[[git-broker]]`, `[[sessions]]`, `[[ADR-005-git-broker]]`, `[[ADR-007-phase1-harnesses]]`, `[[c2-acf-factory]]`
