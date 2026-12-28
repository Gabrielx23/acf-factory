## T-17: Optional Docker Compose deployment and socket proxy

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` (`[[runtime]]` in `acf-project/kb/language/runtime.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `container/`, `internal/runtime/`

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-003-docker-engine-api]]`
- Domain terms: `Engine`, `Client root`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Provide an optional `docker-compose.yml` and hardened Docker socket proxy configuration/binary so `factory serve` can run inside Docker behind a filtering socket proxy. The socket proxy must refuse privileged containers, host mounts outside configured client roots, and unlabelled containers.

### Definition of Done
- [ ] `container/factory/Dockerfile` and `deploy/docker-compose.yml` run the `factory` binary and a hardened socket proxy (`cmd/factory-socket-proxy` or filtering HTTP reverse proxy over `/var/run/docker.sock`), with `factory` speaking only to the socket proxy over an internal network.
- [ ] The filtering socket proxy (`internal/runtime/socket_proxy.go` + `cmd/factory-socket-proxy/main.go`) inspects `POST /containers/create` (and `/v*/containers/create`) and refuses: `Privileged: true`, non-empty `CapAdd`, missing `no-new-privileges:true`, host bind mounts outside allowed client roots, `PidMode`/`NetworkMode: host`, and containers lacking `acf.factory.managed=true`.
- [ ] Unit tests (`internal/runtime/socket_proxy_test.go`) verify allowed session container creation passes and privileged, out-of-root bind mount, and unlabelled container requests are refused (`403 Forbidden`).
- [ ] Stay under 400 changed lines; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Security-gated (`ACF_CHARTER.md`): pre-approved for BP-1 run.
- Fail closed on malformed JSON or unrecognized create payloads.

### Out of scope
- Production Kubernetes/cloud deployment.

### Test plan
- Unit tests in `internal/runtime/socket_proxy_test.go` using `httptest` against a fake upstream Docker socket.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
