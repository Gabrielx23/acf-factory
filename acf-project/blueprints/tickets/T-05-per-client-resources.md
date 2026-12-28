## T-05: Per-client volumes and internal-only networks

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` (`[[runtime]]` in `acf-project/kb/language/runtime.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/runtime/engine.go`, `internal/clients/clients.go`, [SPIKE-01-harness-pinning.md](../spikes/SPIKE-01-harness-pinning.md) (rootless Podman volume UID note)

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-002-egress-proxy]]`, `[[ADR-003-docker-engine-api]]`, `[[ADR-006-supported-platforms]]`, `[[ADR-007-phase1-harnesses]]`, `[[ADR-010-devcontainer-images]]`
- Domain terms: `Engine`, `Login volume`, `Client`, `Client profile`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement idempotent Docker Engine API provisioning and explicit teardown of per-client container resources in `internal/runtime`—login volumes, package-cache and platform-built overlay volumes, and internal-only networks keyed strictly by immutable client `id`. Fail closed on unmanaged or drifted resources while staying compatible with Docker Desktop, Docker Engine, and Podman sockets and fully tested with fake Unix sockets plus opt-in real-engine security tests.

### Definition of Done
- [x] `internal/runtime` provides a stdlib-only Docker Engine API client over Unix socket (reusing `EngineInfo.SocketPath` / `EngineKind` from `internal/runtime/engine.go`, zero third-party SDKs, and no import of `internal/clients`) accepting a pure `ClientResourceSpec` (`ClientID`, `LoginVolumes map[string]string` for `claude`/`agy`, optional `Overlays []string` for platform-built folder keys such as `node-modules`).
- [x] Deterministic, fail-closed resource naming keyed strictly by immutable client `id` (`^[a-z0-9][a-z0-9-]{0,62}$`, matching `internal/clients/clients.go` so client renames never change volume or network names per `clients.md`):
  - Login volumes: caller-supplied names validated against Docker volume syntax (`^[a-z0-9][a-z0-9_.-]{0,127}$`, rejecting `..`) and defaulting to `login-<id>-claude` and `login-<id>-agy` (`ADR-007`, `runtime.md`, `clients.md`).
  - Package-cache volume: `acf-cache-<id>` (`ADR-001`, `ADR-010`).
  - Platform-built overlay volumes: `acf-overlay-<id>-<slug>` for each validated overlay key (`^[a-z0-9][a-z0-9-]{0,31}$`, deduplicated and sorted).
  - Per-client internal-only network: `acf-net-<id>` (`ADR-002`).
- [x] Consistent factory metadata labels applied to every created volume and network: `acf.factory.managed=true`, `acf.factory.client=<id>`, `acf.factory.kind=<login|cache|overlay|client-internal>` (plus `acf.factory.harness=<claude|agy>` on login volumes and `acf.factory.overlay=<slug>` on overlay volumes).
- [x] `EnsureClientResources(ctx, spec)` provisions all required volumes and the internal-only network idempotently via Docker Engine API (`GET /volumes/{name}`, `POST /volumes/create`, `GET /networks/{name}`, `POST /networks/create`):
  - Network creation always sets `"Driver": "bridge"`, `"Internal": true`, and `"EnableIPv6": false` (blocking direct internet and IPv6 egress escapes per `ADR-002`, `S-05`, `S-06`).
  - Repeated calls are idempotent and return deterministic resource identifiers (`ClientResources`), handling Docker Engine and Podman response nuances cleanly (`200`/`201` on create, `404` on missing inspect, empty/null label maps).
  - Fails closed on drift or collision:
    - Existing `acf-net-<id>` must have `Internal == true`, `EnableIPv6 == false`, `acf.factory.managed == "true"`, `acf.factory.kind == "client-internal"`, and `acf.factory.client == <id>`—otherwise refuse with an actionable error.
    - Existing `cache` or `overlay` volume must have `acf.factory.managed == "true"`, matching `acf.factory.kind`, and `acf.factory.client == <id>`—otherwise refuse.
    - Existing `login` volume must have `acf.factory.managed == "true"` and `acf.factory.kind == "login"` (permitting explicit cross-client reuse of a managed login volume per `runtime.md`, while refusing unmanaged or wrong-kind collisions).
  - Rejects invalid/empty `ClientID`, unsupported harness keys (only `claude` and `agy` in Phase 1 per `ADR-007`), invalid volume/overlay names, or invalid/missing socket path before issuing API calls.
- [x] Explicit "delete client data" helper (`RemoveClientResources(ctx, clientID, opts)` per `clients.md`: deleting a client profile leaves volumes intact until explicit confirmation) removes only factory-managed resources labelled `acf.factory.managed=true` and `acf.factory.client=<clientID>`:
  - Removes the client's internal network (`acf-net-<id>`), cache volume, and managed overlay volumes, and removes client-owned login volumes only when `IncludeLoginVolumes` is explicitly true (treating `404` as absent; refusing unmanaged resources or resources owned by another client).
  - Never touches another client's volumes or networks.
- [x] Automated fake-socket unit tests (`go test ./...`) and opt-in real-engine integration tests (`ACF_RUN_SECURITY_TESTS=1 go test -tags=security ./tests/security/...`) pass and clean up all test resources; `go vet ./...` and `sh acf/scripts/local-pipeline.sh` are green.
- [x] `session-sync` checked KB and metrics.

### Constraints
- **Security-critical permission gate (`ACF_CHARTER.md`):** Runtime code (`internal/runtime`) and security tests (`tests/security/`) are permission-gated. Do not start building until Gabriel explicitly approves `T-05` for build; record Gabriel as approver.
- **Bounded context purity (`runtime.md`, `CODING_STANDARDS.md`):** `internal/runtime` must never import `internal/clients`, know about tickets or client business content, or fall back to non-internal networks.
- Follow `acf/rules/coding.md` and `acf-project/CODING_STANDARDS.md` (deep modules, LoB, KISS, YAGNI, fail closed).
- Use Go standard library only (`go.mod` unchanged).
- Stay under 400 changed lines (or pause and ask Gabriel for an explicit waiver/split if full validation and tests exceed 400 LOC).
- **Rootless Podman volume UID note (`SPIKE-01` Sections 4 & 8 #6, `ADR-006`):** Keep Docker Engine API requests compatible with Podman's Docker-compatible socket (standard volume/network create & inspect payloads; no Docker-Desktop-only driver options). Live Linux `rootless Podman` named-volume UID/ownership mapping (`--userns=keep-id` / non-root write verification on fresh named volumes) remains tracked for Linux host verification and the Phase 1 exit gate when building on macOS Apple Silicon.

### Out of scope
- Starting or stopping ephemeral session containers and mounting volumes into containers (`T-07`).
- Shared egress proxy container lifecycle, attachment, and allowlist enforcement (`T-06`, `T-07`).
- Shared-login-volume warning prompts and SQLite audit log writes (`T-11`, `T-16`).
- Per-session service containers (Postgres/MySQL) and Compose stacks (`T-20`, `T-25`).
- HTTP endpoints or UI wiring for "delete client data" (`T-18`).
- Live Linux rootless Podman named-volume UID verification when executed on macOS Apple Silicon (tracked on Linux / Phase 1 exit gate).

### Test plan
- **Unit tests (`internal/runtime/resources_test.go`, fake Unix socket, no container engine required):**
  - First-run `EnsureClientResources`: creates `login-<id>-claude`, `login-<id>-agy`, `acf-cache-<id>`, requested `acf-overlay-<id>-<slug>`, and `acf-net-<id>` with `"Driver": "bridge"`, `"Internal": true`, `"EnableIPv6": false`, and expected `acf.factory.*` labels.
  - Idempotency: second call to `EnsureClientResources` issues zero duplicate creates and returns identical resource names and network ID.
  - Rename invariance: all created volume/network names and labels depend solely on immutable `ClientID`.
  - Shared managed login volume: Client B referencing an existing managed login volume (`acf.factory.managed=true`, `acf.factory.kind=login`) created by Client A succeeds while Client B's cache, overlays, and network remain isolated under Client B's `ClientID`.
  - Fail-closed drift & collision rejections: existing network with `Internal: false`, existing network with `EnableIPv6: true`, unmanaged network/volume lacking `acf.factory.managed=true`, cache/overlay/network labelled for a different client, existing volume with wrong `acf.factory.kind`, invalid `ClientID` (`UPPER`, `../x`, empty), unsupported harness key, invalid volume/overlay name, and engine HTTP `500` / unreachable socket.
  - Podman response compatibility: `200 OK` on create and `null` labels handled cleanly.
  - Explicit `RemoveClientResources`: removes only managed resources labelled for `ClientID`, honours `IncludeLoginVolumes` (`false` keeps login volumes, `true` removes client-owned login volumes), ignores `404`, and refuses/leaves untouched unmanaged or sibling-client resources.
- **Real-engine security integration tests (`tests/security/resources_test.go`, `//go:build security`):**
  - Against the local container engine (`DiscoverEngine`), provision two clients (`t05-a`, `t05-b`) with `EnsureClientResources`, verify distinct internal networks (`Internal == true`, `EnableIPv6 == false`), distinct cache/overlay/login volumes, idempotency on a repeated call, and complete cleanup via `RemoveClientResources` with zero leftover volumes or networks.
- Run `sh acf/scripts/local-pipeline.sh` (and `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh` against the local engine).

### Owner
Gabriel (approved 2026-12-22)

### Definition of Ready check
- [x] Names one bounded context (`runtime`) and its language file (`acf-project/kb/language/runtime.md`).
- [x] Lists applicable decision records, domain terms, and C2 containers.
- [x] Goal has two sentences.
- [x] Every DoD item is verifiable by test or reviewer.
- [x] Includes Out of scope and Test plan.
- [x] No open blocking BP-1 risk applies (`T-02` and `T-04` are Done; Linux rootless Podman named-volume UID verification is explicitly tracked for Linux host / Phase 1 exit gate per `SPIKE-01`).
- [x] Approved by Gabriel (2026-12-22).
