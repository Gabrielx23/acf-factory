## T-22: Per-client secrets via macOS Keychain / Linux secret service

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `clients` (`[[clients]]` in `acf-project/kb/language/clients.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/clients/clients.go`, `internal/sessions/`

### Guardrails
- Decision records: `[[ADR-006-supported-platforms]]`
- Domain terms: `Client`, `Client profile`, `Session`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement a per-client secret store in `internal/clients/secrets.go` backed by macOS Keychain (`security` CLI) and Linux secret service (`secret-tool` / D-Bus), with an injectable backend interface for testing. Inject resolved secrets as environment variables only at session start, ensuring secrets never appear in client profiles, container images, logs, or the audit log (`S-20`).

### Definition of Done
- [ ] `internal/clients/secrets.go` defines a `SecretStore` interface (`Set`, `Get`, `Delete`, `ListNames`) with OS-backed implementations for macOS (`security add-generic-password` / `find-generic-password` / `delete-generic-password` scoped by `acf-factory/<clientID>/<name>`) and Linux (`secret-tool`), failing closed if the OS secret service is unavailable.
- [ ] Client profile stores only secret *names* (`SecretNames []string`), never secret values; `sessions.Manager.Start` resolves values at start and passes them as session env vars without writing them to disk, logs, or audit records (`S-20`).
- [ ] Unit tests (`internal/clients/secrets_test.go`) and security test `S-20` (`tests/security/secrets_test.go`, `//go:build security`) verify cross-client secret isolation and zero secret leakage in profiles/logs/audit.
- [ ] Stay under 400 changed lines; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Bounded context purity: `internal/clients` only; never persist secret values in JSON, SQLite, or logs.

### Out of scope
- `.env` files inside the client root (already visible to that client's sessions).

### Test plan
- Unit tests in `internal/clients/secrets_test.go` with mock command runner + `S-20` in `tests/security/secrets_test.go`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
