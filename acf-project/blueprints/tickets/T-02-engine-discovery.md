## T-02: Container engine discovery

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` (`[[runtime]]` in `acf-project/kb/language/runtime.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-003-docker-engine-api]]`, `[[ADR-006-supported-platforms]]`, `[[ADR-004-go-backend-sqlite]]`
- Domain terms: `Engine`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend` → `Container Engine`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement container engine discovery in `internal/runtime` following the strict `ADR-003` precedence and fail-closed rules, querying engine type, version, and memory over the Docker Engine API. Expose engine status through a clean `runtime` API and verify all macOS and Linux paths using fake Unix sockets.

### Definition of Done
- [ ] Discovery resolves the engine socket in exact `ADR-003` order:
  1. Explicit factory setting (config/override parameter)
  2. `DOCKER_HOST` environment variable
  3. Active Docker CLI context (`~/.docker/config.json` → `~/.docker/contexts/meta/*/meta.json`)
  4. Known platform sockets:
     - macOS (`darwin/arm64`): `desktop-linux` context / `~/.docker/run/docker.sock`
     - Linux (`linux/amd64`, `linux/arm64`): `/var/run/docker.sock`, rootless Docker socket (`$XDG_RUNTIME_DIR/docker.sock`), Podman Docker-compatible socket (`$XDG_RUNTIME_DIR/podman/podman.sock`, `/run/podman/podman.sock`)
- [ ] Fail-closed platform enforcement (`ADR-003`, `ADR-006`):
  - On macOS, if Colima or OrbStack is the active context or configured socket, discovery refuses to use it and returns a clear error naming Docker Desktop's `desktop-linux` context and explaining why.
  - On unsupported platforms (e.g., Windows) or when no supported engine is running, discovery fails closed with a clear message naming the engine/sockets looked for.
- [ ] Queries Docker Engine API (`GET /version` and `GET /info`) over the discovered Unix socket and returns structured `EngineInfo` (engine kind: `docker-desktop` | `docker-engine` | `podman`, socket path, version, OS/arch, total memory bytes).
- [ ] Exposed via a read-only authenticated endpoint (e.g., `GET /api/engine`) wired into `factory serve` (or clean service hook) returning discovered engine status or structured unavailable/refused reason.
- [ ] All unit tests pass with fake Unix sockets (no real Docker daemon required for `go test ./...`), and `sh acf/scripts/local-pipeline.sh` is green.
- [ ] `session-sync` checked KB and metrics.

### Constraints
- **Security-critical permission gate (`ACF_CHARTER.md`):** Runtime code (engine discovery, Docker API) is permission-gated. Before editing or creating runtime engine code in a fresh build session, confirm approval with a named person (or verify recorded approval from Gabriel) and record the approver.
- Only the `runtime` bounded context may talk to the Docker Engine API (`CODING_STANDARDS.md`).
- Use Go's standard library (`net/http` over Unix domain socket) — no heavy third-party Docker SDK dependency needed for discovery (`KISS`/`YAGNI`).
- Keep total diff under 400 changed lines.
- Do not shell out to `docker` or `podman` CLIs.

### Out of scope
- Starting/stopping containers, creating networks/volumes, or building images (deferred to `T-03`, `T-05`, `T-07`, `T-23`).
- Free-memory reservation accounting across running sessions (deferred to `T-07` once sessions exist; `T-02` reports engine total memory from `/info`).
- Settings UI screen (deferred to `T-18`).
- Colima, OrbStack, or Windows support (out of scope for Phase 1 per `ADR-003`/`ADR-006`).

### Test plan
- Unit tests (`go test ./...`) using `net.Listen("unix", ...)` fake HTTP servers returning canned `/version` and `/info` payloads:
  - Precedence order: factory setting beats `DOCKER_HOST`; `DOCKER_HOST` beats active context; active context beats known sockets.
  - macOS (`darwin`): detects Docker Desktop via `desktop-linux` context and `~/.docker/run/docker.sock`; refuses Colima and OrbStack active contexts or sockets with an error naming `desktop-linux`.
  - Linux (`linux`): detects rootful Docker Engine, rootless Docker Engine (`XDG_RUNTIME_DIR/docker.sock`), and Podman (`podman.sock`), classifying each engine kind accurately.
  - Missing/unreachable engine: fails closed with an actionable message naming the searched engine/sockets.
  - Unsupported OS (`windows`): fails closed with unsupported-platform error.
  - `/api/engine` handler returns `200` with `EngineInfo` when available and structured error/unavailable payload (still behind `T-01` auth middleware) when absent.
- Run `sh acf/scripts/local-pipeline.sh` and confirm green exit.

### Owner
Gabriel (approved 2026-12-21)

### Definition of Ready check
- [x] Names one bounded context (`runtime`) and its language file (`acf-project/kb/language/runtime.md`).
- [x] Lists applicable decision records, domain terms, and C2 container.
- [x] Goal is two sentences.
- [x] Every DoD item is verifiable by test or reviewer.
- [x] Includes Out of scope and Test plan.
- [x] No open BP-1 risk applies to this ticket (depends only on `T-01` completing first).
- [x] Approved by Gabriel (2026-12-21).
