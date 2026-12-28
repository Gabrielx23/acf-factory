## T-07a: Hardened session containers and shared egress proxy runtime wiring

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` (`[[runtime]]` in `acf-project/kb/language/runtime.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/runtime/engine.go`, `internal/runtime/resources.go`, `internal/runtime/layer.go`, `container/factory-layer/Dockerfile`, `container/egress-proxy/Dockerfile`, `cmd/factory-egress/main.go`, `tests/security/egress_test.go`

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-002-egress-proxy]]`, `[[ADR-003-docker-engine-api]]`, `[[ADR-006-supported-platforms]]`, `[[ADR-007-phase1-harnesses]]`, `[[ADR-010-devcontainer-images]]`, `[[ADR-015-glibc-devcontainer-base-images]]`
- Domain terms: `Engine`, `Login volume`, `Session`, `Harness`, `Egress proxy`, `Client root`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Shared Egress Proxy`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement Docker Engine API primitives in `internal/runtime` to manage the hardened shared egress proxy container (with per-client network attachment and explicit non-wildcard listener configuration) and to start, inspect, and remove hardened ephemeral session containers with strict isolation and resource caps. Harden `container/factory-layer/Dockerfile` for `$HOME/.cache` and zero setuid/setgid binaries, and verify `S-01`–`S-04` and `S-07`–`S-11` against a real container engine.

### Definition of Done
- [ ] `internal/runtime` implements shared egress proxy container wiring over the Docker Engine API (`EnsureEgressProxy`, `ConfigureEgressClient`, `RemoveEgressClient`, `EgressBlockedEvents`, `StopEgressProxy`) with zero imports of `internal/clients`, `internal/sessions`, or `internal/egress`:
  - Runs the shared egress proxy container (`acf-factory-egress`) hardened: `Privileged: false`, `CapDrop: ["ALL"]`, `SecurityOpt: ["no-new-privileges:true"]`, `ReadonlyRootfs: true`, non-root `User: "65532:65532"`, bounded memory/PIDs caps, factory labels (`acf.factory.managed=true`, `acf.factory.kind=egress-proxy`), and explicit `tmpfs` mount `/run/egress` with `rw,nosuid,nodev,noexec,mode=0700,size=4m,uid=65532,gid=65532` (`T-06` blind-review carry-forward).
  - Fails closed if an existing container named `acf-factory-egress` is unmanaged or drifted (wrong kind/managed label or insecure flags).
  - Attaches the proxy container idempotently to the client's verified internal network (`acf-net-<id>`), inspects the proxy's IPv4 address on `acf-net-<id>`, and invokes `/factory-egress ctl set-client <clientID> <csv-allowlist> <proxyIP>:0` via the Docker Engine Exec API (`POST /containers/{id}/exec`, `POST /exec/{id}/start`, `GET /exec/{id}/json`), enforcing an explicit non-wildcard `listen_addr` (`T-06` blind-review carry-forward) and returning the assigned `ListenAddr` (`host:port`).
  - Supports `RemoveEgressClient` (removes client listener via `ctl remove-client` and disconnects `acf-net-<id>`) and `EgressBlockedEvents` (queries `ctl events`).
- [ ] `internal/runtime` implements hardened ephemeral session container primitives (`StartSessionContainer`, `StopSessionContainer`, `InspectSessionContainer`, `EngineMemorySnapshot`):
  - Pure `SessionContainerSpec` validated fail-closed before any API call: valid `SessionID`, `ClientID`, `Harness` (`claude`|`agy`), non-empty `Image`, clean non-symlink existing directory `ClientRoot` (rejecting `/`, `..`, `.ssh`), `WorkDir` strictly inside `/work`, non-root `User` (`uid:gid` refusing `0`/`root`), non-root `SessionHome` (default `/home/agent`), valid `NetworkName` (`acf-net-<id>`), valid `LoginVolume`, `CacheVolume`, optional `Overlays` (mount relative path strictly inside `/work` -> volume name), positive finite `MemoryMB`, `CPUs`, `PIDs`, and clean `Env` entries (no NUL/CR/LF).
  - Verifies target network `acf-net-<id>` is a managed internal-only IPv6-off bridge network (`isManagedNet`, `Internal == true`, `EnableIPv6 == false`) before container creation; refuses unmanaged or non-internal networks.
  - Unconditionally enforces container hardening in `POST /containers/create`: `Privileged: false`, `CapDrop: ["ALL"]`, `CapAdd: nil`, `SecurityOpt: ["no-new-privileges:true"]`, `ReadonlyRootfs: true`, `Tmpfs: {"/tmp": "rw,noexec,nosuid,nodev,size=64m"}`, `Memory: MemoryMB * 1024 * 1024`, `MemorySwap: Memory` (swap disabled so `S-09` hits the memory cap deterministically), `NanoCpus`, `PidsLimit`, empty `PidMode`/`IpcMode`/`UTSMode`/`UsernsMode`, and `NetworkMode: acf-net-<id>`.
  - Mounts **only**: bind mount `ClientRoot` -> `/work` (`ReadOnly: spec.ReadOnlyWork`), selected harness login volume (`$SessionHome/.claude` for `claude` or `$SessionHome/.gemini` for `agy` — never both), `CacheVolume` -> `$SessionHome/.cache`, and optional `Overlays` -> `/work/<rel>`.
  - Applies factory labels: `acf.factory.managed=true`, `acf.factory.kind=session`, `acf.factory.client=<clientID>`, `acf.factory.session=<sessionID>`, `acf.factory.harness=<harness>`, and optional `acf.factory.ticket=<ticketID>`.
  - Rolls back (force-removes) the created container if `POST /containers/{id}/start` fails.
  - `StopSessionContainer(ctx, containerID)` inspects container labels first, refuses unmanaged or non-session containers (`ErrResourceDrift`), stops with short timeout (`POST /containers/{id}/stop?t=5`), and removes (`DELETE /containers/{id}?force=true&v=false` so named client volumes are never removed), treating `404` as already removed.
  - `EngineMemorySnapshot(ctx)` returns engine `TotalMemoryBytes` (from `/info`), sum of configured memory limits across running factory-managed containers (`ReservedBytes`), and derived `AvailableBytes`.
- [ ] `container/factory-layer/Dockerfile` updated (approved 2026-12-24): pre-creates `${hdir}/.cache` owned by `${SESSION_UID}:${SESSION_GID}` (`0700`) so empty `acf-cache-<id>` mounts writable under `--read-only`, and strips setuid/setgid bits (`find / -xdev -perm /6000 -exec chmod a-s {} + 2>/dev/null || true`) so zero setuid/setgid binaries exist (`S-08`).
- [ ] Fake-socket unit tests (`internal/runtime/session_test.go`) cover egress proxy wiring, exec stream demux, session container creation/hardening/rollback/stop, memory snapshot, and all fail-closed drift/validation paths.
- [ ] Real-engine security tests (`tests/security/session_test.go`, `//go:build security`) verify **`S-01`, `S-02`, `S-03`, `S-04`, `S-07`, `S-08`, `S-09`, `S-10`, `S-11`** against two test clients (`t07-a`, `t07-b`) on the `T-03` factory layer image for both `claude` and `agy` sessions wired through the `T-06` shared egress proxy, plus stop-removes-container while keeping `/work` files and named volumes intact.
- [ ] `go vet ./...`, `go test ./...`, `sh acf/scripts/local-pipeline.sh`, and `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh` pass cleanly; in-session blind review (`Gemini Neon (High)`) returns `APPROVE`.
- [ ] `session-sync` checked KB and metrics.

### Constraints
- **Security-critical permission gate (`ACF_CHARTER.md`):** Approved by Gabriel on 2026-12-24 for `internal/runtime`, `container/factory-layer/Dockerfile`, and `tests/security/session_test.go`.
- **400-LOC waiver:** Explicitly granted by Gabriel on 2026-12-24 to keep `T-07a` cohesive with fake-socket tests and the `S-01`–`S-04`, `S-07`–`S-11` security test suite.
- **Bounded context purity:** `internal/runtime` must never import `internal/clients`, `internal/sessions`, or `internal/egress`, nor know about tickets/client profiles.
- Use Go standard library only (`go.mod` unchanged).
- Follow `acf/rules/coding.md` and `acf-project/CODING_STANDARDS.md` (deep modules, LoB, KISS, YAGNI, fail closed).

### Out of scope
- Session lifecycle orchestration, broken-profile checks, single-writer folder locks, and max-concurrent-session caps (`T-07b`).
- Git worktree management (`T-08`), TTY/WebSocket terminal attachment (`T-09`), interactive harness login (`T-11`), git broker (`T-14`/`T-15`), SQLite audit log (`T-16`), crash orphan recovery (`T-19`), service containers (`T-20`), plain-TCP host dependency forwarding (`T-21`).
- Live Linux rootless Podman verification when running on macOS Apple Silicon (tracked for Linux / Phase 1 exit gate).

### Test plan
- **Unit tests (`internal/runtime/session_test.go`, fake Unix socket, no engine required):**
  - `EnsureEgressProxy`: creates `acf-factory-egress` with `ReadonlyRootfs`, `CapDrop: ["ALL"]`, `no-new-privileges:true`, `65532:65532`, `tmpfs /run/egress` containing `mode=0700`, `uid=65532`, `gid=65532`; idempotent on repeated calls; refuses unmanaged/drifted proxy container.
  - `ConfigureEgressClient` / `RemoveEgressClient` / `EgressBlockedEvents`: attaches proxy to `acf-net-<id>`, inspects proxy IPv4 on that network, runs Docker Exec API with explicit `<proxyIP>:0` `listen_addr` (never empty/wildcard), demuxes multiplexed stdout/stderr, parses JSON response, and fails closed on missing IP or non-zero exec exit code.
  - `StartSessionContainer` / `StopSessionContainer`: verifies exact hardening flags (`CapDrop: ["ALL"]`, `no-new-privileges:true`, `ReadonlyRootfs`, `/tmp` tmpfs, `Memory == MemorySwap`, `NanoCpus`, `PidsLimit`, `NetworkMode: acf-net-<id>`), single client root bind at `/work` (RW and RO), single harness login volume (`$HOME/.claude` vs `$HOME/.gemini`), cache volume at `$HOME/.cache`, validated overlays under `/work`, factory labels, rollback on start failure, and refusal of unmanaged/non-session containers on stop (`v=false`).
  - Fail-closed validation: invalid IDs, root user (`0`/`root`/`0:1000`), symlink or `/` `ClientRoot`, `WorkDir` escaping `/work`, overlay escaping `/work`, unmanaged/non-internal network, zero/negative caps, unsafe env strings.
  - `EngineMemorySnapshot`: sums running factory-managed container memory caps against `/info` `MemTotal`.
- **Real-engine security tests (`tests/security/session_test.go`, `//go:build security`):**
  - Provisions `t07-a` and `t07-b` via `EnsureClientResources`, starts shared egress proxy via `EnsureEgressProxy` + `ConfigureEgressClient`, starts hardened `claude` and `agy` session containers over the `T-03` factory layer image, and asserts `S-01`, `S-02`, `S-03`, `S-04`, `S-07`, `S-08`, `S-09`, `S-10`, `S-11`, plus stop-removes-container while preserving `/work` files and named volumes.
- Run `sh acf/scripts/local-pipeline.sh` and `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh`.

### Owner
Gabriel (approved 2026-12-24; 400-LOC waiver granted 2026-12-24)

### Definition of Ready check
- [x] Names one bounded context (`runtime`) and its language file (`acf-project/kb/language/runtime.md`).
- [x] Lists applicable decision records, domain terms, and C2 containers.
- [x] Goal has two sentences.
- [x] Every DoD item is verifiable by test or reviewer.
- [x] Includes Out of scope and Test plan.
- [x] BP-1 multi-context scope risk resolved by splitting `T-07` into `T-07a` (`runtime`) and `T-07b` (`sessions`); `T-03`, `T-05`, and `T-06` are Done.
- [x] Approved by Gabriel (2026-12-24).
