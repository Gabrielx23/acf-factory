## SPIKE-01: Verify and pin Linux container installs for Claude Code and Antigravity CLI

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` (`[[runtime]]` in `acf-project/kb/language/runtime.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-006-supported-platforms]]`, `[[ADR-007-phase1-harnesses]]`, `[[ADR-010-devcontainer-images]]`
- Domain terms: `Harness`, `Dev container file`, `Login volume`, `Session`
- Containers (C2): `[[c2-acf-factory]]` (`Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Verify reproducible, pinned Linux (`arm64` and `amd64`) container installation methods for both Phase 1 harnesses (`claude` and `agy`) running as a non-root user with a read-only root filesystem and isolated login volumes. Produce a concrete spike report (`acf-project/blueprints/spikes/SPIKE-01-harness-pinning.md`) documenting exact install commands, pinned versions, runtime prerequisites, writable paths, and required outbound API hosts so `T-03` can be readied and built without guesswork.

### Definition of Done
- [ ] `acf-project/blueprints/spikes/SPIKE-01-harness-pinning.md` exists and documents for **both** `claude` and `agy`:
  - Official Linux `arm64` and `amd64` install method and exact pinned version (with source URL / evidence).
  - Required base runtime dependencies (e.g., Node.js version, `ca-certificates`, `git`, `glibc`/musl) needed on top of arbitrary devcontainer base images.
  - Exact binary paths and version-check commands (`claude --version`, `agy --version`).
  - Exact writable paths required at runtime when the container runs with `--read-only`, `--cap-drop=ALL`, `--security-opt=no-new-privileges`, non-root user, small `/tmp`, and login volumes mounted at `CLAUDE_CONFIG_DIR` (`claude`) and `~/.gemini` (`agy`).
  - Verified behavior when each harness attempts self-update or telemetry under read-only root + allowlist (must not crash startup).
  - Verified list of outbound `host:port` endpoints required for login and normal operation (for default client allowlists in `T-04`/`T-06`).
- [ ] Every verified command/behavior is backed by evidence (either live throwaway container execution output on the local container engine or cited official documentation; any item that could not be empirically run is explicitly marked `unconfirmed` with the exact reason).
- [ ] No production Dockerfiles, Go code, or unapproved permission-gated files are created or modified by this spike (output location under `acf-project/blueprints/spikes/` approved by Gabriel, 2026-12-21).
- [ ] `sh acf/scripts/local-pipeline.sh` passes.
- [ ] `session-sync` checked KB and metrics (flagging any unconfirmed domain facts or proposed ADR updates if discovered).

### Constraints
- Read-only investigation plus writing the single spike report at `acf-project/blueprints/spikes/SPIKE-01-harness-pinning.md`.
- If running throwaway verification containers locally, do not mount `~/.ssh`, host home, or host harness credentials (`~/.claude`, `~/.gemini`); use temporary empty volumes/directories and remove all test containers and volumes when done.
- Do not guess version numbers, package names, or API hostnames; cite exact sources or mark `unconfirmed`.
- Keep changes under 400 lines.

### Out of scope
- Writing production Dockerfiles or factory layer build scripts (deferred to `T-03`).
- Implementing `git`/`gh` wrappers or localhost forwarder binaries (deferred to `T-03`/`T-14`/`T-21`).
- Writing Go code or `go.mod` (deferred to `T-01`).
- Editing `acf-project/blueprints/bp-1-phase1.md` (risk removal in `bp-1-phase1.md` happens with human approval after spike review).

### Test plan
- Reviewer verifies `acf-project/blueprints/spikes/SPIKE-01-harness-pinning.md` covers all 6 checklist sub-items for both `claude` and `agy` with concrete evidence and zero ungrounded guesses.
- If a local container engine (Docker Desktop / Docker Engine / Podman) is running, include captured command output proving both binaries execute `--version` inside a throwaway Linux container with `--read-only`, `--cap-drop=ALL`, `--security-opt=no-new-privileges`, and a non-root UID.
- Run `sh acf/scripts/local-pipeline.sh` and confirm green exit.

### Owner
Gabriel (approved 2026-12-21)

### Definition of Ready check
- [x] Names one bounded context (`runtime`) and its language file (`acf-project/kb/language/runtime.md`).
- [x] Lists applicable decision records, domain terms, and C2 container.
- [x] Goal is two sentences.
- [x] Every DoD item is verifiable by test or reviewer.
- [x] Includes Out of scope and Test plan.
- [x] Removes an open BP-1 risk rather than depending on one.
- [x] Approved by Gabriel (2026-12-21).
