## T-14: Host-side git broker for reads (`fetch`, `pull`, `ls-remote`, `gh`)

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `git-broker` (`[[git-broker]]` in `acf-project/kb/language/git-broker.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/clients/clients.go`, `container/factory-layer/git-wrapper`, `container/factory-layer/gh-wrapper`

### Guardrails
- Decision records: `[[ADR-005-git-broker]]`
- Domain terms: `Git broker`, `Client root`, `Session`, `Client`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Git Broker`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement the host-side git broker in `internal/gitbroker` serving per-session Unix domain sockets with per-session tokens for read-only remote `git` (`fetch`, `pull`, `ls-remote`) and allowlisted read-only `gh` commands (`pr view`, `pr list`, `pr checks`, `run view`, `run list`, `repo view`). Enforce client-root repo containment, per-client credentials (`SSHHostAlias` / `GHConfigDir`), and disabled host git hooks (`S-14`, `S-16`).

### Definition of Done
- [ ] `internal/gitbroker` manages per-session Unix socket listeners (`0600`) bound to a single session ID + random 256-bit per-session bearer token; rejects requests with missing/mismatched token or mismatched session socket (`S-16`).
- [ ] Validates that the target repository path resolves strictly inside that session's `ClientRoot` (refusing `..` or symlink escapes to other clients or host paths).
- [ ] Allows only read-only `git` subcommands (`fetch`, `pull`, `ls-remote`) and allowlisted read-only `gh` subcommands (`pr view`, `pr list`, `pr checks`, `pr diff`, `run view`, `run list`, `repo view`, `issue view`, `issue list`), refusing all write commands (handled in `T-15`) and unknown subcommands fail-closed.
- [ ] Executes host `git` with `-c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.sshCommand=<client-safe-ssh-or-false> -c filter.*.clean= -c filter.*.smudge= -c diff.external=` and `GIT_CONFIG_NOSYSTEM=1` (`S-14`), using the client's `SSHHostAlias` / `GHConfigDir`.
- [ ] Unit tests (`internal/gitbroker/reads_test.go`) and security tests (`tests/security/git_broker_test.go`, `//go:build security`) cover `S-14` (planted hook/fsmonitor/sshCommand never runs on host) and `S-16` (cross-session socket/token rejected).
- [ ] Stay under 400 changed lines in `internal/gitbroker`; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Security-gated (`ACF_CHARTER.md`): pre-approved for BP-1 run.
- Fail closed on any invalid token, path escape, or unallowlisted subcommand.

### Out of scope
- Write operations (`push`, `gh pr create`, `gh pr comment`) and UI approval queue (`T-15`).

### Test plan
- Unit tests in `internal/gitbroker/reads_test.go` + security tests `S-14`, `S-16` in `tests/security/git_broker_test.go`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
