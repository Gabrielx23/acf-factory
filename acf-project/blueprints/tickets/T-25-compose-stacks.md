## T-25: Per-session Docker Compose stacks and broker actions

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` + `git-broker` (`[[runtime]]`, `[[git-broker]]`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/runtime/services.go`, `internal/gitbroker/`

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-003-docker-engine-api]]`, `[[ADR-005-git-broker]]`
- Domain terms: `Service container`, `Session`, `Git broker`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Git Broker`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement per-session Docker Compose stack validation and startup in `internal/runtime/compose.go` on the session's private network, refusing unsafe host mounts, privileged services, Docker socket mounts, or unlisted host ports (`S-22`). Add compose service restart/rebuild broker actions in `internal/gitbroker` so a session can restart or rebuild its own stack services safely.

### Definition of Done
- [ ] `internal/runtime/compose.go` parses `docker-compose.yml` / `compose.yaml`, validates every service fail-closed (refuses `privileged: true`, `cap_add`, `network_mode: host`, `pid: host`, `ipc: host`, Docker socket binds, host bind mounts outside the client root, and host port bindings outside the client profile), and starts/stops the sanitized services on the session's private network (`S-22`).
- [ ] `internal/gitbroker` exposes allowlisted `compose restart <service>` and `compose rebuild <service>` actions scoped strictly to the calling session's stack (auto-approved when client profile allows).
- [ ] Unit tests (`internal/runtime/compose_test.go`, `internal/gitbroker/compose_test.go`) and security test `S-22` (`tests/security/compose_test.go`, `//go:build security`) verify unsafe compose rejection and session-scoped restart/rebuild.
- [ ] Stay under 400 changed lines per package; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Security-gated (`ACF_CHARTER.md`): pre-approved for BP-1 run.
- Fail closed on any unrecognized or host-reaching compose directive.

### Out of scope
- Multi-host Swarm/Kubernetes.

### Test plan
- Unit tests in `internal/runtime/compose_test.go` and `internal/gitbroker/compose_test.go` + `S-22` in `tests/security/compose_test.go`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
