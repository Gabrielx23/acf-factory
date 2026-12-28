## T-24: One-off devcontainer setup session

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `sessions` (`[[sessions]]` in `acf-project/kb/language/sessions.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/sessions/`, `internal/runtime/devcontainer.go`

### Guardrails
- Decision records: `[[ADR-010-devcontainer-images]]`
- Domain terms: `Dev container file`, `Session`, `Client`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement a one-off devcontainer setup session launcher in `internal/sessions/devcontainer_setup.go` for repositories lacking `.devcontainer/devcontainer.json`. The session runs with a fixed task to inspect the repo and draft `.devcontainer/devcontainer.json` for user review, without auto-committing.

### Definition of Done
- [ ] `Manager.StartDevcontainerSetup(ctx, clientID, repoRelPath)` verifies `.devcontainer/devcontainer.json` is missing (or allows explicit regenerate), starts a writing session on the profile's default base image with a fixed prompt/task instructing the harness to create `.devcontainer/devcontainer.json`, and returns the session handle.
- [ ] Ensures nothing is committed or pushed automatically; exposes `HasDevcontainer(clientRoot, repoRelPath)` helper for UI/session start flows.
- [ ] Unit tests (`internal/sessions/devcontainer_setup_test.go`) verify detection of missing `.devcontainer/devcontainer.json`, fixed-task session launch, and no auto-commit.
- [ ] Stay under 400 changed lines; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Bounded context purity: `internal/sessions` only; calls `Runtime` interface.

### Out of scope
- Devcontainer image building (`T-23`).

### Test plan
- Unit tests in `internal/sessions/devcontainer_setup_test.go`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
