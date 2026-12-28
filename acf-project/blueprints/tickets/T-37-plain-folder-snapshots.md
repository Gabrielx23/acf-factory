## T-37: Plain-folder projects and private snapshot history

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `sessions` (`[[sessions]]` in `acf-project/kb/language/sessions.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-014-git-and-plain-folder-projects]]`
- Domain terms: `Snapshot`, `Session`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`, `Private Snapshot Store`, `State & Audit DB`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Support non-git plain-folder projects via private snapshots stored strictly under `<data-dir>/snapshots/` (never inside the project or mounted into sessions, `S-25`), with exclude lists, file-size limits, diffs for blind review, fingerprint-bound verification, logged restore undo, single-writer lock, and automatic upgrade when initialized as a git repo.

### Definition of Done
- [ ] `internal/sessions/snapshots.go` stores snapshots under `<data-dir>/snapshots/` (`0700`) and metadata in SQLite (`snapshots` table in `factory.db`), refusing overlapping `dataDir` / client roots (`S-25`).
- [ ] Applies default excludes (`node_modules`, `.git`, `dist`, `build`, etc.) + `Project.SnapshotExcludes` and size limit (`DefaultSnapshotMaxFileBytes = 10 MiB` or `Project.SnapshotMaxFileBytes`), reporting all skipped files with reasons.
- [ ] Implements `CaptureSnapshot`, `CurrentFingerprint`, `DiffSnapshots` (unified diff + flagging files changed outside session), and `RestoreSnapshot` (refuses while write lock held, restores modified/deleted files, removes added files, appends `audit.KindSnapshotRestore`).
- [ ] `sessions.Manager` exposes `ExecInSession`, passes `RequireBlindReview` to `gitbroker`, skips broker attachment and captures a `start` snapshot for plain folders, and automatically switches to git mode if `.git` appears.
- [ ] Unit tests in `internal/sessions/snapshots_test.go` and security test `S-25` in `tests/security/snapshots_test.go`.

### Constraints
- Never create `.git` or snapshot files inside the client's project folder.

### Out of scope
- Git worktree management (covered by `T-08`).

### Test plan
- Unit tests in `internal/sessions/snapshots_test.go` and security test `S-25` in `tests/security/snapshots_test.go`.

### Owner
Gabriel (BP-1 approved 2026-12-26)
