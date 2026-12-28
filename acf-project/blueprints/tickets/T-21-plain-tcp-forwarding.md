## T-21: Plain TCP forwarding in egress proxy and localhost forwarder

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `egress` (`[[egress]]` in `acf-project/kb/language/egress.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/egress/`, `cmd/factory-egress/`, `container/factory-layer/`

### Guardrails
- Decision records: `[[ADR-002-egress-proxy]]`
- Domain terms: `Egress proxy`, `Allowlist`, `Client`
- Containers (C2): `[[c2-acf-factory]]` (`Shared Egress Proxy`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Extend `internal/egress` and the in-session localhost forwarder (`cmd/factory-forwarder` or `container/factory-layer/`) to support allowlisted plain TCP forwarding for listed host ports (`host_ports`) and outside `host:port` dependencies (`external_tcp`). Enforce strict per-client allowlist checks so unlisted host ports or outside endpoints are refused (`S-19`).

### Definition of Done
- [ ] `internal/egress` supports plain-TCP CONNECT/tunneling or dedicated per-port TCP listeners on the proxy for allowlisted `host:port` and `host_ports` entries, resolving outside hostnames proxy-side and refusing any unlisted `host:port` (including ports only in another client's profile, `S-19`).
- [ ] In-session localhost forwarder (`cmd/factory-forwarder/main.go`, wired into `container/factory-layer/Dockerfile`) binds `127.0.0.1:<port>` inside the session for each listed `host_port` and tunnels through the egress proxy to the host service; surfaces clear connection-refused/forward-down errors when the host service is down.
- [ ] Unit tests (`internal/egress/tcp_forward_test.go`) and security test `S-19` (`tests/security/egress_tcp_test.go`, `//go:build security`) verify allowed host/outside TCP forwarding and refusal of unlisted ports.
- [ ] Stay under 400 changed lines; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Security-gated (`ACF_CHARTER.md`): pre-approved for BP-1 run.
- Fail closed: never allow raw IP bypasses or unlisted ports.

### Out of scope
- Service containers (`T-20`), Compose stacks (`T-25`).

### Test plan
- Unit tests in `internal/egress/tcp_forward_test.go` + `S-19` in `tests/security/egress_tcp_test.go`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
