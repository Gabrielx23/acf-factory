---
id: ADR-019
type: decision
context: git-broker
status: Accepted
approver: Gabriel
tags: [adr, git-broker, macos, egress, security]
links: ["[[git-broker]]", "[[egress]]", "[[runtime]]", "[[ADR-005-git-broker]]", "[[ADR-006-supported-platforms]]", "[[c2-acf-factory]]"]
updated: 2026-12-27
---

# ADR-019: Egress-tunneled loopback transport for the git broker on macOS Docker Desktop

## Context
`ADR-005` routes remote `git` and `gh` commands from session containers to the host-side git broker over a per-session Unix domain socket bind-mounted at `/run/acf-git-broker/broker.sock`. During BP-1 Phase 1 Exit Gate verification on macOS Apple Silicon (`arm64`, Docker Desktop `20.10.14`), `git push` inside a session container returned `dial unix /run/acf-git-broker/broker.sock: connect: connection refused` because Docker Desktop on macOS does not bridge Unix domain sockets between the macOS host kernel and the Linux VM over virtiofs/gRPC-FUSE.
Evidence: BP-1 Phase 1 Exit Gate live verification (2026-12-26), `internal/gitbroker/broker.go`, `internal/runtime/session.go`, `internal/sessions/sessions.go`, `cmd/factory-helper/main.go`, `cmd/factory/main.go`

## Decision
Keep Unix domain sockets as the default git-broker transport on Linux (Docker Engine and rootless Podman). On macOS with Docker Desktop (`runtime.GOOS == "darwin"` and `engine.Kind == runtime.EngineDockerDesktop`), enable an optional loopback-only TCP listener (`EnableLoopbackTCP: true`) in `internal/gitbroker`:
- Bind strictly to `127.0.0.1:0` (never `0.0.0.0`).
- Expose only `POST /v1/sessions/{id}/exec`, requiring the exact session ID and constant-time 256-bit per-session `Bearer` token (`401 Unauthorized` for missing, invalid, unknown, or cross-session tokens).
- Do not bind-mount a host Unix socket into the session container. Instead, merge the broker's ephemeral loopback port into the per-client egress proxy `host_ports` allowlist (without exposing it via `ACF_HOST_PORTS` / `factory-forwarder`), and pass `ACF_GIT_BROKER_ADDR=host.acf.internal:<port>`, `ACF_GIT_BROKER_SESSION=<id>`, and `ACF_GIT_BROKER_TOKEN=<token>`.
- `factory-helper` validates the `host.acf.internal:<port>` target, opens an HTTP `CONNECT` tunnel through `ACF_EGRESS_PROXY`, and forwards the request to `/v1/sessions/{id}/exec`.
- Reuse the exact same host-side containment, push gate, approval queue, and audit logging as the Unix socket handler.
- Strip all `ACF_GIT_BROKER_*` env keys from user and secret env maps so callers cannot override broker routing.

## Alternatives rejected
- Binding the broker to `0.0.0.0`: exposes the broker listener to LAN/non-loopback interfaces unnecessarily.
- Putting GitHub or SSH credentials into session containers on macOS: violates `ADR-005`.
- Launching `factory-forwarder` for the broker port: exposes the broker port unnecessarily on container `127.0.0.1` instead of tunneling only inside `factory-helper`.

## Consequences
- Restores full host-side git-broker functionality on macOS Docker Desktop while keeping Linux Unix-socket isolation unchanged.
- Adds a narrow loopback-only TCP path on macOS Docker Desktop guarded by the per-client egress proxy allowlist and per-session 256-bit bearer tokens (`S-16` parity).
- Requires blind review and Linux Docker Engine / rootless Podman verification before closing BP-1 Phase 1.
Related: `[[git-broker]]`, `[[egress]]`, `[[runtime]]`, `[[ADR-005-git-broker]]`, `[[ADR-006-supported-platforms]]`, `[[c2-acf-factory]]`
