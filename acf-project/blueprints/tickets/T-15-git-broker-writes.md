## T-15: Host-side git broker for writes and approval queue

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `git-broker` (`[[git-broker]]` in `acf-project/kb/language/git-broker.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/gitbroker/`, `internal/clients/clients.go`

### Guardrails
- Decision records: `[[ADR-005-git-broker]]`, `[[ADR-013-local-verification-and-push-gate]]`
- Domain terms: `Git broker`, `Client root`, `Session`, `Client`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Git Broker`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Extend `internal/gitbroker` to handle remote write requests (`git push`, `gh pr create`, `gh pr comment`) with a host-side approval queue, optional ticket-branch push auto-approval, fast-forward and non-protected branch enforcement, and permanent refusal of `gh pr merge` (`S-15`). Expose HTTP endpoints/methods for the UI to list, inspect diff summaries, and approve or deny pending write requests.

### Definition of Done
- [ ] Handles `git push`, `gh pr create`, and `gh pr comment`; permanently refuses `gh pr merge`, `--force`/`-f`/`--force-with-lease` pushes, pushes to `main`/`master` or any branch other than the session's assigned ticket branch, and non-fast-forward pushes (`S-15`).
- [ ] Queues write requests with diff summary (`files`, `insertions`, `deletions`, `targetBranch`, `command`) for explicit human approval (`Approve(id)` / `Deny(id)`), unless `GitPolicy.AutoApproveTicketPush == true` AND the request is a fast-forward `git push` to the session's ticket branch (`gh pr create` and `gh pr comment` always require manual approval).
- [ ] Emits structured `BrokerDecision` events (approved, denied, auto-approved, refused) for the audit log (`T-16`).
- [ ] Unit tests (`internal/gitbroker/writes_test.go`) and security tests (`tests/security/git_broker_test.go`, `//go:build security`) verify `S-15` (push to `main`, force-push, cross-client repo push, `gh pr merge` all refused) and approval queue flow.
- [ ] Stay under 400 changed lines in `internal/gitbroker`; `go vet ./...` passes; blind review returns `APPROVE`.

### Constraints
- Security-gated (`ACF_CHARTER.md`): pre-approved for BP-1 run.
- Never run host git hooks, `fsmonitor`, `sshCommand`, or custom filters.

### Out of scope
- Pipeline + blind review push gate integration (`T-36`).

### Test plan
- Unit tests in `internal/gitbroker/writes_test.go` + `S-15` in `tests/security/git_broker_test.go`.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
