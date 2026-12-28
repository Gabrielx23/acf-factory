# Blueprint: BP-2 — Linux Hardening & Exit Gate (Docker Engine & Rootless Podman)

- **Status:** Approved
- **Approver:** Gabriel (2026-12-27)
- **Prerequisite:** BP-1 (macOS Apple Silicon Phase 1, `acf-project/blueprints/bp-1-phase1.md`) + `acf-project/kb/decisions/ADR-020-phase1-macos-only.md` (`Accepted`)
- **Architecture:** `c1-acf-factory`, `c2-acf-factory`
- **Charter & standards:** `acf-project/ACF_CHARTER.md`, `acf-project/CODING_STANDARDS.md`

## Scope

### Goal
Harden and empirically verify `acf-factory` on Linux `x86_64` and `arm64` across rootful Docker Engine, rootless Docker Engine, and rootless Podman without weakening fail-closed isolation invariants (`ADR-001`–`ADR-019`) or regressing macOS Docker Desktop support. Keep per-session Unix-socket git broker transport on Linux (`ADR-005`, `ADR-019`).

### Current state
- Full Phase 1 codebase exists and passes Exit Gates 1–7 on macOS Apple Silicon (`arm64`, Docker Desktop `20.10.14`; see `acf-project/blueprints/bp-1-phase1.md`).
- Linux cross-compilation succeeds (`GOOS=linux GOARCH=amd64 go build ./...` and `GOOS=linux GOARCH=arm64 go build ./...`).
- Existing Linux code is retained intact per `ADR-020`:
  - Engine discovery (`internal/runtime/engine.go`) supports `/var/run/docker.sock`, `$XDG_RUNTIME_DIR/docker.sock`, `$XDG_RUNTIME_DIR/podman/podman.sock`, and `/run/podman/podman.sock`.
  - Git broker (`internal/gitbroker/broker.go`, `cmd/factory/main.go:shouldEnableBrokerLoopbackTCP`) keeps `EnableLoopbackTCP == false` on Linux and uses per-session Unix domain sockets.
  - Secret store (`internal/clients/secrets.go`) uses `secret-tool` on Linux (`ADR-017`).
  - Container Dockerfiles (`container/factory-layer/Dockerfile`, `container/egress-proxy/Dockerfile`, `container/factory/Dockerfile`) and `deploy/docker-compose.yml` target Linux containers.
- None of the above Linux/Podman paths have been live-tested on native Linux Docker Engine or rootless Podman. Concrete gaps and risks identified during code review are captured in the work packages and Risk list below.

### How to run this Blueprint with `agy` on Linux
1. **Approve before building:** Have Gabriel set `Status: Approved` and `Approver: Gabriel (<date>)` on this blueprint before starting build tickets.
2. **Respect permission gates:** Per `acf-project/ACF_CHARTER.md`, ask for explicit human approval before editing security-critical paths (`internal/runtime`, `internal/egress`, `internal/gitbroker`, `container/*/Dockerfile`, `deploy/docker-compose.yml`, `tests/security`).
3. **One ticket per work package:** Break each `L-XX` work package below into a focused ticket under `acf-project/blueprints/tickets/L-XX-<slug>.md` (single bounded context, < 400 changed lines, with tests), execute with `acf/skills/build-from-spec.md`, then run `acf/skills/blind-review.md` in a fresh read-only session.
4. **Verify per engine profile:** On each Linux host/engine, run `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh` with `DOCKER_HOST` pointing at each engine socket:
   - Rootful Docker Engine: `unix:///var/run/docker.sock`
   - Rootless Docker Engine: `unix://$XDG_RUNTIME_DIR/docker.sock`
   - Rootless Podman: `unix://$XDG_RUNTIME_DIR/podman/podman.sock`
5. **Hard constraints:**
   - Do **not** enable `EnableLoopbackTCP` on Linux (`ADR-019`).
   - Do **not** add Redis or SQLite to `T-20` `dependencies.services` (Postgres/MySQL only; Postgres+Redis runs via `T-25` per-session `compose.yaml`).
   - Do **not** push the external `agentic-coding-framework` repository (`c956e75` / `v0.2.5`) unless Gabriel explicitly asks.
   - Do **not** regress macOS Apple Silicon (Docker Desktop) behavior.

## Work packages

### Slice 1 — Engine, network, UID mapping, and git broker socket parity
1. **L-01** (`runtime`, *security-gated*) — **Linux engine discovery, socket & internal network parity.**
   - Files: `internal/runtime/engine.go`, `internal/runtime/resources.go`, `internal/runtime/*_test.go`.
   - Verify and harden discovery across rootful Docker (`/var/run/docker.sock`), rootless Docker (`$XDG_RUNTIME_DIR/docker.sock`), and rootless Podman (`$XDG_RUNTIME_DIR/podman/podman.sock`, `/run/podman/podman.sock`).
   - Confirm `EngineInfo` parsing (`Kind`, `Version`, `OS`, `Arch`, `TotalMemory`), `Internal: true` + `EnableIPv6: false` network creation/inspection under Podman (`netavark`/pasta/slirp4netns), and volume label inspection.
2. **L-02** (`runtime`, *security-gated*) — **Linux UID mapping, bind mounts, SELinux & named volume ownership.**
   - Files: `internal/runtime/session.go`, `internal/runtime/resources.go`, `container/factory-layer/Dockerfile`.
   - Resolve host-UID vs container-UID (`defaultSessionUser = "1000:1000"`) mismatches on rootful Docker (when host UID != 1000), rootless Docker, and rootless Podman (`UsernsMode: "keep-id"` or equivalent safe UID alignment without granting root or capabilities).
   - Verify writable named volumes (`login`, `cache`, `overlay` init via `initOverlayVolumes`) and `/work` client root bind mounts on rootless Podman (`SPIKE-01` residual #6) and enforcing SELinux hosts (safe relabeling strategy without broad relabeling of shared/host paths).
3. **L-03a** (`git-broker`, *security-gated*) — **Linux Unix-socket broker permissions & Close cleanup.**
   - Files: `internal/gitbroker/broker.go`, `internal/gitbroker/*_test.go`.
   - Confirm `shouldEnableBrokerLoopbackTCP` stays `false` on all Linux engines (`ADR-019`).
   - Ensure per-session `broker.sock` directory/socket permissions remain fail-closed (`0700` per-session dir + socket permissions compatible with host/container UID mapping) so non-root container UIDs can connect on rootful Docker (even if host UID != 1000) and rootless Podman while blocking other sessions/clients (`S-14`, `S-15`, `S-16`).
   - Optional BP-1 review follow-up: zero `b.tcpPort` in `Broker.Close()` and confirm whether `Broker.TCPPort()` is needed outside tests.
4. **L-03b** (`runtime`, *security-gated*) — **Linux session container broker socket bind-mount verification.**
   - Files: `internal/runtime/session.go`, `cmd/factory-helper/main.go`.
   - Verify `/run/acf-git-broker/broker.sock` bind mount is reachable by `factory-helper` inside `--read-only --cap-drop=ALL --security-opt=no-new-privileges` containers on Docker Engine and rootless Podman, and that `ACF_GIT_BROKER_ADDR` is never set on Linux.

### Slice 2 — Egress proxy, builds, services, and compose stacks
5. **L-04a** (`egress`, *security-gated*) — **Egress proxy host gateway & plain-TCP forwarding on Linux/Podman.**
   - Files: `internal/egress/proxy.go`, `internal/egress/policy.go`, `cmd/factory-egress/main.go`.
   - Verify proxy-side DNS resolution, IPv6 blocking, and `host_ports` forwarding (`S-05`, `S-06`, `S-19`) when `ACF_EGRESS_HOST_TARGET` is configured for Docker Engine (`host.docker.internal`) vs Podman (`host.containers.internal`), without allowing arbitrary host/loopback escapes.
6. **L-04b** (`runtime`, *security-gated*) — **Egress proxy container wiring for Linux Docker Engine & rootless Podman.**
   - Files: `internal/runtime/egress_proxy.go`.
   - Replace hardcoded `host.docker.internal:host-gateway` assumption with engine-aware configuration (`EngineDockerEngine` vs `EnginePodman` using `host.containers.internal` / rootless host gateway support).
   - Verify `/run/egress` tmpfs (`uid=65532,gid=65532`) and `ExecContainer` control socket calls on rootless Podman and rootless Docker.
7. **L-05** (`runtime`, *security-gated*) — **Linux devcontainer builds (`x86_64`/`arm64`), service containers & compose stacks.**
   - Files: `internal/runtime/devcontainer.go`, `internal/runtime/build_api.go`, `internal/runtime/services.go`, `internal/runtime/compose.go`.
   - Ensure devcontainer + factory-layer builds work on Podman-only Linux hosts where the `docker` CLI is absent (use `BuildImageAPI` or `podman` cleanly without falling back to unsafe settings, `S-21`).
   - Verify native `linux/amd64` and `linux/arm64` execution of pinned `claude` (`2.1.352`) and `agy` (`1.6.1`) under hardened flags (`SPIKE-01` residuals #1 and #2, including Alpine/musl `claude doctor` / `ripgrep` if minimal Alpine images are tested).
   - Verify `T-20` Postgres/MySQL services (`S-18`) and `T-25` Compose stacks (`S-22`) on Docker Engine and rootless Podman.

### Slice 3 — Secrets, sessions, Factory-in-Docker, and Exit Gate matrix
8. **L-06a** (`clients`) — **Linux secret service (`secret-tool`) live verification & test parity.**
   - Files: `internal/clients/secrets.go`, `internal/clients/secrets_test.go`, `tests/security/secrets_test.go`.
   - Live-test `secret-tool` (`ADR-017`) with a real D-Bus Secret Service keyring and on headless Linux without D-Bus (confirming fail-closed `ErrSecretServiceUnavailable` with actionable message and zero secret leakage, `S-20`).
   - Update `tests/security/secrets_test.go` (which currently passes `"darwin"` to `NewOSSecretStore`) so Linux `secret-tool` paths are exercised as well.
9. **L-06b** (`sessions`) — **Linux harness login (`agy` without D-Bus), case-sensitive locks & egress sync cleanup.**
   - Files: `internal/sessions/sessions.go`, `internal/sessions/login.go`, `internal/sessions/recovery.go`.
   - Live-test `claude` (`CLAUDE_CONFIG_DIR`) and `agy` (`~/.gemini`, `agy login --no-browser`) inside D-Bus-free Linux session containers (`SPIKE-01` residual #3); if `agy` OAuth requires keyring/fallback, document findings or draft an ADR.
   - Verify case-sensitive path locking and git worktree isolation on Linux filesystems.
   - Optional BP-1 review follow-up: serialize per-client `ConfigureEgressClient*` across concurrent git/plain-folder starts and re-sync egress on `Stop`/`Recover` when the last git session ends.
10. **L-07** (`runtime`, *security-gated*) — **Factory-in-Docker (`T-17`) hardening on Linux.**
    - Files: `deploy/docker-compose.yml`, `internal/runtime/socket_proxy.go`, `container/factory/Dockerfile`.
    - Verify `socket-proxy` + `factory` compose stack on rootful Docker (`/var/run/docker.sock`, `ACF_DOCKER_GID`), rootless Docker, and rootless Podman sockets.
11. **L-08** (`tests/security`, *security-gated*) — **Linux Phase 1 Parity Exit Gate Matrix.**
    - Run `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh` (`S-01`–`S-25` for `claude` and `agy`) and Gates 2–7 on:
      - Linux `x86_64` — Docker Engine (rootful + rootless) and rootless Podman
      - Linux `arm64` — Docker Engine (rootful + rootless) and rootless Podman
    - Record verified evidence in the matrix below, run cross-family blind review, and draft a superseding ADR restoring Linux as an officially supported platform (updating `ADR-020` / `ACF_CHARTER.md` with Gabriel's approval).

## Dependencies
- `L-01` precedes `L-02`, `L-04b`, `L-05`, and `L-07`.
- `L-02` and `L-03a` precede `L-03b`.
- `L-02` precedes `L-05`.
- `L-04a` precedes `L-04b`.
- `L-01`–`L-07` precede `L-08`.
- `L-06a` and `L-06b` can run in parallel with Slice 2 once `L-01`/`L-02` settle container runtime assumptions.

## Risk list

| Risk | Type | Applies to | Removal |
| --- | --- | --- | --- |
| Rootless Podman UID/userns mapping (`keep-id`) mismatches `/work`, named volumes (`login`, `cache`, `overlay`), or `broker.sock` permissions | Technical unknown | `L-02`, `L-03a`, `L-03b` | Live rootless Podman UID & bind-mount verification in `L-02`/`L-03b` (`SPIKE-01` #6) |
| Rootless Podman / rootless Docker host-gateway resolution (`host.containers.internal` vs hardcoded `host.docker.internal:host-gateway`) breaks `host_ports` forwarding | Technical unknown | `L-04a`, `L-04b` | Engine-aware host target wiring and live `S-19` test on Docker Engine + rootless Podman |
| Enforcing SELinux (Fedora/RHEL) rejects bind mounts on `/work` or `broker.sock` with `EACCES` | Technical unknown | `L-02`, `L-03b`, `L-07` | Test on enforcing SELinux host and choose minimal, non-destructive labeling strategy |
| `agy` OAuth token persistence fails inside D-Bus-free Linux session containers | Technical unknown | `L-06b` | Live `agy login --no-browser` check in `L-06b`; draft ADR if file-backed keyring or API-key guidance is required (`SPIKE-01` #3) |
| Headless Linux lacks `secret-tool` / D-Bus Secret Service (`ADR-017`) | Environment constraint | `L-06a` | Confirm fail-closed `ErrSecretServiceUnavailable` with clear error message and zero secret leakage (`S-20`) |
| Podman-only Linux hosts lack the `docker` CLI during `T-23` devcontainer builds (`internal/runtime/devcontainer.go`) | Technical gap | `L-05` | Route builds via `BuildImageAPI` or explicit Podman path while preserving `S-21` sanitization |
| Native `linux/amd64` execution of pinned `claude` (`2.1.352`) and `agy` (`1.6.1`), plus Alpine/musl `ripgrep` | Technical unknown | `L-05`, `L-08` | Verify directly on `linux/amd64` host (`SPIKE-01` #1 and #2) |

## Linux Exit Gate checklist
To be verified on Linux `x86_64` and `arm64` (Docker Engine rootful/rootless and rootless Podman):
- [ ] Gate 1: Automated security test suite (`S-01`–`S-25`) passes for both `claude` and `agy` (`ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh`).
- [ ] Gate 1b: Linux keeps per-session Unix-socket git broker transport (`EnableLoopbackTCP == false`, `ACF_GIT_BROKER_ADDR` unset; `ADR-019`).
- [ ] Gate 2: Under 2 s from click to working terminal (image pre-built); keystroke to echo under 30 ms; factory + egress proxy under 250 MB RAM.
- [ ] Gate 3: Two clients run side-by-side sessions on a 16 GB machine for a working day with zero cross-client access in the audit log.
- [ ] Gate 4: Node + SQLite and Java + Postgres + Redis (`T-25` per-session `compose.yaml`) run their tests with no manual setup beyond the client profile.
- [ ] Gate 5: ACF screens display this repo and ACF's two examples accurately; ADR flip updates frontmatter status/approver/updated only; Grill me and blind review launch as sessions.
- [ ] Gate 6: Git ticket completes build → local pipeline → cross-family blind review → local metrics → approved push, with no CI.
- [ ] Gate 7: Plain-folder ticket completes snapshot diff → pipeline → blind review → local metrics → clean start-snapshot restore.

| Host / Arch | Engine | Gate 1 (`S-01`–`S-25`) | Unix Broker (`ADR-019`) | Gates 2–7 | Notes |
| --- | --- | --- | --- | --- | --- |
| Linux `x86_64` | Docker Engine (rootful) | pending | pending | pending | |
| Linux `x86_64` | Docker Engine (rootless) | pending | pending | pending | |
| Linux `x86_64` | Podman (rootless) | pending | pending | pending | |
| Linux `arm64` | Docker Engine (rootful) | pending | pending | pending | |
| Linux `arm64` | Docker Engine (rootless) | pending | pending | pending | |
| Linux `arm64` | Podman (rootless) | pending | pending | pending | |

<!-- Based on the Agentic Coding Framework by Gabriel Slawski (CC BY 4.0) -->
