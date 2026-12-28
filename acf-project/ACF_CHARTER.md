# ACF charter

## Project profile
- **Project:** acf-factory
- **Profile:** greenfield
- **Repository mode:** single-repo (public repository under Apache 2.0, alongside ACF)
- **Pipeline mode:** local-only (`acf/scripts/local-pipeline.sh`)
- **Platforms (phase 1):** macOS Apple Silicon (Docker Desktop), 16 GB RAM minimum. No Windows, no Colima/OrbStack. Linux x86_64 and arm64 (Docker Engine and rootless Podman) hardening and exit-gate verification are deferred to BP-2 (ADR-020); existing Linux code is retained.
- **Phase 1 targets:**
  - **Security:** fail closed; a compromised session for client X cannot read client Y's files, logins, secrets, or network, nor host home or Docker socket.
  - **Speed:** under 2 s from click to working terminal (with image built); keystroke to echo under 30 ms.
  - **Footprint:** factory + egress proxy under 250 MB RAM.

## Models and harnesses

Phase 1 product harnesses supported by the factory are **Claude Code** (`claude`) and **Antigravity CLI** (`agy`). For building this repository right now, `agy` is the active harness; blind review runs in a fresh read-only session using a stronger model (`Gemini 4 Neon`) and is marked `same-family` until a second model-family harness (e.g., `claude`) is configured for cross-family review.

| Role | Harness / Model | Version |
| --- | --- | --- |
| Build | Antigravity CLI (`agy`) — Gemini 4 Hydrogen | `agy 1.6.1` |
| Blind review | Antigravity CLI (`agy`) — Gemini 4 Neon (`same-family`, fresh session) | `agy 1.6.1` |

Upgrade models only via `acf/skills/model-eval.md` + `acf/templates/model-transition.md`.

## Default ticket budgets (optional, for API-metered runners)
Leave `unmetered` when using subscription tools (Claude Code, Cursor, agy, Copilot).

| Job type | Max tokens | Max cost (USD) | Warn / Stop |
| --- | --- | --- | --- |
| Build / Frontend | unmetered | unmetered | - |
| Probe / Define | unmetered | unmetered | - |
| Blind review | unmetered | unmetered | - |

## Conditional gates (when to pause or skip)
- **Skip Blueprint:** single-container change, < 100 LOC, no new terms or ADRs.
- **Ticket scope cap:** one bounded context per ticket, under 400 changed lines, with its own tests.
- **Trigger `probe`:** any unconfirmed domain term or conflicting business rule.
- **Human signoff gate before build:** DB schema migration, public API contract change, auth/security rule change, or breaking change.
- **Ask before changing (standard ACF):** `acf/`, root `AGENTS.md`, `acf-project/ACF_CHARTER.md`, `acf-project/evaluation-set/`, `acf-project/blueprints/`, `acf-project/retrospectives/`, CI config, dependency manifests, lock files.
- **Ask before changing (project security-critical code):**
  - Runtime code (engine discovery, Docker API, dev container image builds, volumes, networks, service containers)
  - Egress proxy code (per-client allowlists, DNS resolution, HTTP(S) and plain TCP forwarding)
  - Git broker code (host-side remote `git` and `gh` execution, approval enforcement, compose broker actions)
  - Dockerfiles and container build definitions
  - Security test suite (S-01 through S-25)

## Job catalogue (autonomy starts at level 1)
- `kickoff` (greenfield) · `kb-ingest` · `probe` · `decision-record` · `architecture-view` · `build-from-spec` · `frontend-build` · `blind-review` · `session-sync`

<!-- Evidence: acf-project/kb/raw/processed/software-factory-plan.md, person: Gabriel (2026-12-21) -->
<!-- Template from the Agentic Coding Framework by Gabriel Slawski (CC BY 4.0) -->
