## T-20: Per-session service containers (Postgres, MySQL)

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` (`[[runtime]]` in `acf-project/kb/language/runtime.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/runtime/session.go`, `internal/clients/clients.go`

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-003-docker-engine-api]]`
- Domain terms: `Service container`, `Session`, `Client`, `Engine`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement per-session service container management (Postgres, MySQL) in `internal/runtime/services.go` on the session's private internal network with a 512 MB default memory cap and optional per-client data volume. Ensure service containers are unreachable from other clients or sessions (`S-18`) and removed when the session closes.

### Definition of Done
- [ ] `internal/runtime/services.go` implements `StartServiceContainer(ctx, ServiceContainerSpec)` and `StopSessionServices(ctx, sessionID)`:
  - Attaches only to the session's verified internal-only network (`acf-net-<clientID>` or per-session private network), with `Privileged: false`, `CapDrop: ["ALL"]` (or minimal required DB caps if non-root, preferring non-root), `no-new-privileges:true`, memory cap (`512 MB` default), and labels (`acf.factory.managed=true`, `acf.factory.kind=service`, `acf.factory.client=<clientID>`, `acf.factory.session=<sessionID>`, `acf.factory.service=<name>`).
  - Supports optional per-client named data volume (`acf-svc-<clientID>-<name>`) when `PersistData == true`, and removes the service container (keeping persistent volume if `PersistData`) when the session stops.
  - Fails closed with clear service-specific error if a service container fails to start or health-check, allowing the session to report which service failed.
- [ ] Fake-socket unit tests (`internal/runtime/services_test.go`) and security test `S-18` (`tests/security/services_test.go`, `//go:build security`) verify service isolation across clients/sessions and cleanup on session stop.
- [ ] Stay under 400 changed lines; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Security-gated (`ACF_CHARTER.md`): pre-approved for BP-1 run.
- `internal/runtime` must never import `internal/clients` or `internal/sessions`.

### Out of scope
- Full Docker Compose project stacks (`T-25`).

### Test plan
- Unit tests in `internal/runtime/services_test.go` + `S-18` in `tests/security/services_test.go`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
