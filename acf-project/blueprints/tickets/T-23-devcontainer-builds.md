## T-23: Dev container image builds and config sanitization

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` (`[[runtime]]` in `acf-project/kb/language/runtime.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/runtime/layer.go`, `container/factory-layer/Dockerfile`

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-010-devcontainer-images]]`, `[[ADR-015-glibc-devcontainer-base-images]]`
- Domain terms: `Dev container file`, `Engine`, `Harness`, `Session`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement dev container image building in `internal/runtime/devcontainer.go` using the devcontainer CLI (or deterministic config-hash image builder) cached by a hash of `.devcontainer/devcontainer.json` and the pinned harness version. Sanitize and refuse/ignore host-reaching settings (`initializeCommand`, `privileged`, `capAdd`, extra `mounts`, `runArgs`, host networking, Docker socket, and Docker-in-Docker; `S-21`), failing closed on build errors.

### Definition of Done
- [ ] Parses `.devcontainer/devcontainer.json` (handling JSONC comments/trailing commas), computes a deterministic cache key (`sha256(normalizedConfig + harnessVersion + arch)`), and returns cached image tag if present without rebuilding.
- [ ] Strips/ignores host-reaching settings (`initializeCommand`, `privileged`, `capAdd`, `mounts`, `runArgs`, `--net=host`, Docker socket mounts, `docker-in-docker` / `docker-outside-of-docker` features) and returns a structured `IgnoredSettings []string` warning list (`S-21`).
- [ ] Builds the base devcontainer image + applies the `T-03` factory layer for the host architecture; on build failure, returns the build log and never silently falls back to an old cached image.
- [ ] Unit tests (`internal/runtime/devcontainer_test.go`) and security test `S-21` (`tests/security/devcontainer_test.go`, `//go:build security`) verify config hashing, host-reaching setting stripping, warning reporting, and fail-closed build error handling.
- [ ] Stay under 400 changed lines; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Security-gated (`ACF_CHARTER.md`): pre-approved for BP-1 run.
- `internal/runtime` only; never execute `initializeCommand` on the host.

### Out of scope
- One-off devcontainer setup session (`T-24`).

### Test plan
- Unit tests in `internal/runtime/devcontainer_test.go` + `S-21` in `tests/security/devcontainer_test.go`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
