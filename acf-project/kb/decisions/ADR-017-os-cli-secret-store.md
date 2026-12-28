---
id: ADR-017
type: decision
context: clients
status: Accepted
approver: Gabriel
tags: [adr, clients, secrets, security]
links: ["[[clients]]", "[[ADR-004-go-backend-sqlite]]", "[[ADR-006-supported-platforms]]", "[[c2-acf-factory]]"]
updated: 2026-12-26
---

# ADR-017: Use OS credential CLIs (`security -i` / `secret-tool`) with stdin secret transport

## Context
`T-22` stores per-client secrets in macOS Keychain or Linux secret service without persisting secret values in JSON profiles, SQLite, logs, or container images (`S-20`). Native Keychain CGO bindings complicate static cross-platform builds.
Evidence: `acf-project/blueprints/tickets/T-22-client-secrets.md`, `internal/clients/secrets.go`

## Decision
Implement `clients.SecretStore` via the platform CLIs behind an injectable `CommandRunner`:
- On macOS (`darwin`): pass hex-encoded secret values (`-X <hex>`) over stdin to `security -i` (`add-generic-password`) so secret values never appear in process `argv` (`ps`) or trigger shell/quoting issues; read via `security find-generic-password -w` and delete via `security delete-generic-password`.
- On Linux (`linux`): pass secret values over stdin to `secret-tool store`; read via `secret-tool lookup`, list via `secret-tool search`, and remove via `secret-tool clear`.
Fail closed with `ErrSecretServiceUnavailable` if the OS CLI is missing or inaccessible.
Evidence: `internal/clients/secrets.go`, `internal/clients/secrets_test.go`, `tests/security/secrets_test.go`

## Alternatives rejected
- Passing secrets via `security -w <value>` on argv: leaks secrets to local process listings (`ps`).
- CGO Security.framework / libsecret bindings: breaks `CGO_ENABLED=0` single-binary builds and complicates Linux headless builds.

## Consequences
- Preserves CGO-free static builds and prevents argv secret exposure on macOS.
- Headless Linux environments without D-Bus/`secret-tool` fail closed for clients declaring secrets.
Related: `[[clients]]`, `[[ADR-004-go-backend-sqlite]]`, `[[ADR-006-supported-platforms]]`, `[[c2-acf-factory]]`
