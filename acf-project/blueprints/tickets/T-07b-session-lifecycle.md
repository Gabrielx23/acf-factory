## T-07b: Ephemeral session lifecycle manager (`internal/sessions`)

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `sessions` (`[[sessions]]` in `acf-project/kb/language/sessions.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/clients/clients.go`, `internal/egress/policy.go`, `internal/runtime/session.go`, `internal/runtime/egress_proxy.go`

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-002-egress-proxy]]`, `[[ADR-007-phase1-harnesses]]`, `[[ADR-014-git-and-plain-folder-projects]]`
- Domain terms: `Session`, `Harness`, `Client`, `Client profile`, `Client root`, `Allowlist`, `Egress proxy`, `Login volume`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Shared Egress Proxy`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement the ephemeral session lifecycle manager (`internal/sessions.Manager`) orchestrating session start, inspection, listing, and stop strictly through a narrow `Runtime` interface without calling the container engine directly. Enforce client profile validity, single-writer folder locking, concurrent session caps, and engine free-memory checks, failing closed and preserving client work on disk across stops and start failures.

### Definition of Done
- [ ] `internal/sessions` defines a narrow `Runtime` interface (satisfied by `*runtime.EngineClient` without `internal/sessions` ever touching the Docker Engine API directly) covering `EnsureClientResources`, `EnsureEgressProxy`, `ConfigureEgressClient`, `StartSessionContainer`, `StopSessionContainer`, and `EngineMemorySnapshot`.
- [ ] `Manager` (`NewManager(store, rt, opts)`) exposes `Start(ctx, StartRequest)`, `Stop(ctx, sessionID)`, `Get(sessionID)`, `List()`, and `CloseAll(ctx)`:
  - Loads client record via `clients.Store.Get(clientID)` and **fails closed** if the client is missing or `Record.Broken == true` (`clients.md`: broken profiles never start sessions).
  - Resolves and validates harness (`claude` or `agy`, defaulting to `profile.DefaultHarness`), selected login volume (`profile.LoginVolumes[harness]`), image (explicit request image or `profile.DefaultBaseImage`, refusing empty), and optional relative project/worktree path (must stay strictly inside client root -> mapped cleanly under `/work`, refusing `..`, absolute paths, or symlink escapes).
  - Enforces **single-writer concurrency** (`sessions.md`, `software-factory-plan.md`): at most one active writing session (`ReadOnly == false`) may hold the same canonical working directory (client root or project/worktree path) at a time; a second writer is refused (`ErrWriteLockHeld`), while read-only review sessions (`ReadOnly == true`) are permitted alongside a writer and mount `/work` read-only.
  - Enforces **max concurrent sessions** cap (`MaxConcurrentSessions`, configurable with sensible default): refuses new starts when full with an error listing currently running session IDs (`ErrMaxSessionsReached`).
  - Enforces **engine free-memory gate** (`runtime.md`): checks `EngineMemorySnapshot(ctx)` before container start and refuses if `profile.Limits.MemoryMB` exceeds available engine memory (also accounting for in-flight reservations), naming the available free memory in the error (`ErrInsufficientMemory`).
  - Orchestrates start in order: (1) `EnsureClientResources`, (2) `EnsureEgressProxy`, (3) `ConfigureEgressClient` with `profile.Allowlist`, (4) formats proxy env vars via `egress.ClientProxyEnv(ep.ListenAddr)`, (5) `StartSessionContainer` with profile root, mapped `WorkDir`, `ReadOnlyWork`, single harness login volume, cache volume, limits, proxy env, and labels.
  - Fails closed with clean rollback: if any step fails after reserving capacity/locks or creating a container, releases the writer lock and memory reservation so subsequent starts are never wedged.
  - `Stop(ctx, sessionID)` calls `Runtime.StopSessionContainer`, marks the session stopped with `StoppedAt`, releases its writer lock, and leaves client files on disk and client volumes untouched.
- [ ] Unit tests (`internal/sessions/sessions_test.go`) with a fake `Runtime` cover every DoD item and edge case (no container engine required).
- [ ] Real-engine smoke test in `tests/security/` verifies `sessions.Manager` driving `*runtime.EngineClient` starts and stops isolated Client A and Client B sessions end-to-end.
- [ ] `go vet ./...`, `go test ./...`, `sh acf/scripts/local-pipeline.sh`, and `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh` pass cleanly; in-session blind review (`Gemini Neon (High)`) returns `APPROVE`.
- [ ] `session-sync` checked KB and metrics.

### Constraints
- **Security-critical permission gate (`ACF_CHARTER.md`):** Approved by Gabriel on 2026-12-24.
- **Bounded context purity (`sessions.md`, `CODING_STANDARDS.md`):** `internal/sessions` must never call Docker Engine HTTP endpoints or Unix sockets directly (always through the `Runtime` interface).
- Stay under 400 changed lines for production code in `internal/sessions` (keep total diff focused and minimal).
- Use Go standard library only (`go.mod` unchanged).
- Follow `acf/rules/coding.md` and `acf-project/CODING_STANDARDS.md` (deep modules, LoB, KISS, YAGNI, fail closed).

### Out of scope
- Git worktree creation/removal (`T-08`).
- Container TTY attachment, WebSocket streaming, and scrollback (`T-09`).
- HTTP API routes and UI panes (`T-09`, `T-10`, `T-18`).
- Interactive harness login flow and shared-account audit warnings (`T-11`, `T-16`).
- SQLite session/audit persistence (`T-16`) and crash/restart orphan recovery (`T-19`).
- Service containers (`T-20`), host dependency TCP forwarding (`T-21`), Keychain secrets (`T-22`), plain-folder snapshots (`T-37`).

### Test plan
- **Unit tests (`internal/sessions/sessions_test.go`, fake `Runtime`):**
  - Start/Stop happy paths for `claude` and `agy`: verifies `EnsureClientResources`, `EnsureEgressProxy`, `ConfigureEgressClient`, formatted proxy env (`ACF_EGRESS_PROXY`, `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`), single harness login volume, mapped `/work/<rel>`, limits, and container removal on stop.
  - Broken client profile refused (`ErrClientBroken`) before calling runtime.
  - Invalid harness, missing image, and workdir traversal (`../outside`, symlink escape) refused before calling runtime.
  - Concurrency: second writing session on same folder refused (`ErrWriteLockHeld`); read-only review session allowed concurrently with writer and sets `ReadOnlyWork: true`; lock released after `Stop` or failed `Start`.
  - Max concurrent sessions cap: refuses with running session IDs listed (`ErrMaxSessionsReached`).
  - Engine memory gate: refuses when requested `MemoryMB` exceeds `AvailableBytes`, naming free memory in the error (`ErrInsufficientMemory`), and reserves in-flight memory cleanly across concurrent starts.
  - Egress proxy / runtime start failure: fails closed without starting container or leaking locks.
- **Real-engine end-to-end smoke test (`tests/security/session_test.go`, `//go:build security`):**
  - Drives `sessions.Manager` backed by real `clients.Store` and `*runtime.EngineClient` to start and stop Client A and Client B sessions and verify cleanup + file preservation.
- Run `sh acf/scripts/local-pipeline.sh` and `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh`.

### Owner
Gabriel (approved 2026-12-24)

### Definition of Ready check
- [x] Names one bounded context (`sessions`) and its language file (`acf-project/kb/language/sessions.md`).
- [x] Lists applicable decision records, domain terms, and C2 containers.
- [x] Goal has two sentences.
- [x] Every DoD item is verifiable by test or reviewer.
- [x] Includes Out of scope and Test plan.
- [x] Predecessors `T-04`, `T-06`, and `T-07a` cover all dependencies; BP-1 multi-context risk resolved by split.
- [x] Approved by Gabriel (2026-12-24).
