## T-08: Git worktree per ticket

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `sessions` (`[[sessions]]` in `acf-project/kb/language/sessions.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/clients/clients.go`, `internal/sessions/`

### Guardrails
- Decision records: `[[ADR-005-git-broker]]`, `[[ADR-014-git-and-plain-folder-projects]]`
- Domain terms: `Client root`, `Session`, `Client`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement host-side git worktree creation, listing, and removal per ticket inside `internal/sessions` so each ticket session works in an isolated worktree under the client root. Enforce strict path containment inside the client root and disable all host git hooks, `core.fsmonitor`, `core.sshCommand`, and custom filters on every `git` invocation.

### Definition of Done
- [ ] `internal/sessions/worktree.go` implements `CreateWorktree(ctx, clientRoot, repoRelPath, ticketID, branchName)`, `RemoveWorktree(ctx, clientRoot, repoRelPath, worktreePath, force)`, and `ListWorktrees(ctx, clientRoot, repoRelPath)`:
  - Validates `clientRoot` (existing non-symlink directory), `repoRelPath` (strictly inside `clientRoot`, resolving symlinks and refusing `..` or escapes), `ticketID` (safe slug `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`), and `branchName` (validates safe branch name, refusing `main`, `master`, or `HEAD`).
  - Places worktrees deterministically inside the client root (e.g., `<clientRoot>/.worktrees/<repo-slug>/<ticketID>` or `<repoPath>/.worktrees/<ticketID>` — strictly inside `clientRoot`, never outside), rejecting any path or symlink that resolves outside `clientRoot`.
  - Runs host `git` with hardened environment and `-c` flags disabling hooks (`core.hooksPath=/dev/null`), `core.fsmonitor=false`, `core.sshCommand=false`, and custom filters (`filter.*.clean=`, `filter.*.smudge=`, `diff.external=`), and sanitized env (`GIT_CONFIG_NOSYSTEM=1`, `GIT_TERMINAL_PROMPT=0`).
  - `CreateWorktree` creates the worktree and branch (or attaches to existing ticket branch if `branch` already exists locally) and returns the canonical `WorktreeInfo` (`Path`, `RelPath` relative to `clientRoot`, `Branch`, `TicketID`).
  - `RemoveWorktree` refuses any path outside `clientRoot` and removes the worktree cleanly (pruning stale worktree admin metadata).
- [ ] Unit tests (`internal/sessions/worktree_test.go`) using real temporary `git init` repos cover:
  - Creating, listing, and removing a ticket worktree inside `clientRoot`.
  - Refusing `repoRelPath` or `worktreePath` escaping `clientRoot` (including symlink escapes).
  - Refusing `main`/`master` branch targets or invalid ticket IDs.
  - Verifying a planted `post-checkout` / `pre-commit` hook, `core.fsmonitor`, or `core.sshCommand` in the repo's `.git/config` does NOT execute during worktree operations.
- [ ] Stay under 400 changed lines for production code in `internal/sessions`.
- [ ] `go vet ./...` passes cleanly; blind review returns `APPROVE`.

### Constraints
- Bounded context purity: `internal/sessions` only; no Docker Engine API calls.
- Follow `acf/rules/coding.md` and `acf-project/CODING_STANDARDS.md` (host git safety, fail closed).

### Out of scope
- Remote git operations (`fetch`, `pull`, `push`, `gh`) handled by `git-broker` (`T-14`/`T-15`).
- Plain-folder snapshots (`T-37`).

### Test plan
- Unit tests in `internal/sessions/worktree_test.go` with temp git repos and planted hooks/config traps.

### Owner
Gabriel (BP-1 pre-approved 2026-12-24)
