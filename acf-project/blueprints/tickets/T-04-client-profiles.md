## T-04: Client profiles, root validation, and data-dir storage

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `clients` (`[[clients]]` in `acf-project/kb/language/clients.md`)
- Repo: `acf-factory` (single-repo)

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-002-egress-proxy]]`, `[[ADR-004-go-backend-sqlite]]`, `[[ADR-005-git-broker]]`, `[[ADR-013-local-verification-and-push-gate]]`, `[[ADR-014-git-and-plain-folder-projects]]`
- Domain terms: `Client`, `Client root`, `Client profile`, `Allowlist`
- Containers (C2): `[[c2-acf-factory]]` (`Factory Backend`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement the `clients` bounded context (`internal/clients`) defining the pretty-printed JSON `Client profile` schema, strict fail-closed `Client root` and `Allowlist` validation, broken-root detection, and atomic file storage under `<data-dir>/clients/`. Deliver comprehensive unit tests verifying every isolation invariant without touching container runtime or HTTP layers.

### Definition of Done
- [ ] `internal/clients` defines the `Client profile` JSON schema grounded in `clients.md`, `ADR-001`, `ADR-002`, `ADR-005`, `ADR-013`, and `ADR-014`:
  - `id`: immutable client identifier (`^[a-z0-9][a-z0-9-]{0,62}$`), preserved across renames and rejected if mutated on update.
  - `name` (non-empty display name) and optional `color` (UI identity frame color).
  - `root`: absolute host path to the single `Client root`.
  - `projects`: list of projects inside `root` (`path` relative to `root` without `..` escape, `kind`: `"git"` | `"plain-folder"`, optional plain-folder `snapshot_excludes` and `snapshot_max_file_bytes` per `ADR-014`).
  - `default_harness`: `"claude"` | `"agy"` (`ADR-007`), optional `default_base_image` fallback (`ADR-010`).
  - `login_volumes`: per-harness named volume references (defaulting to `login-<id>-claude` and `login-<id>-agy`).
  - `limits`: positive resource caps (`memory_mb` default `2048`, `service_memory_mb` default `512`, `cpus`, `pids`).
  - `allowlist`: non-empty list of `host:port` entries (plus helper returning default required harness endpoints from [SPIKE-01](../spikes/SPIKE-01-harness-pinning.md) Section 6 for `claude` and `agy`).
  - `dependencies`: optional declared host ports, external `host:port` dependencies, and service container specs (configuration data only; never starts containers).
  - `secret_names`: list of secret key names only (never stores secret values, `S-20`).
  - `git_policy`: `ssh_host_alias`, `gh_config_dir`, `auto_approve_ticket_push` (default `false`), `require_blind_review` (default `true`; local pipeline requirement is invariant and has no disable flag per `ADR-013`).
- [ ] Save validation fails closed on every unsafe `Client root`:
  - Rejects empty, relative, non-existent, or non-directory paths.
  - Rejects `/` and the current user's home directory (`$HOME` / `os.UserHomeDir()`).
  - Rejects symlinks (both when `root` itself is a symlink and when any ancestor path component is a symlink, verified via `os.Lstat` and `filepath.EvalSymlinks`).
  - Rejects `.ssh` itself, any path inside `~/.ssh`, or any root directory containing a `.ssh` entry.
  - Rejects any root identical to, nested inside, or surrounding (parent of) another saved client's `root`.
  - Rejects any root identical to, nested inside, or surrounding the factory's own `<data-dir>` (`S-25`).
- [ ] Save validation fails closed on `Allowlist` and profile invariants:
  - Rejects an empty `Allowlist` (`clients.md`).
  - Rejects malformed entries (must be valid `hostname:port` with port `1`–`65535`), raw IPv4/IPv6 addresses (`ADR-002`, `S-05`), and GitHub git/API hosts (`github.com`, `api.github.com`, `*.github.com` per `clients.md`/`ADR-005`).
  - Rejects invalid `id`, invalid `default_harness`, invalid project relative paths (absolute or escaping `root`), non-positive resource limits, or attempts to change an existing profile's immutable `id`.
- [ ] Storage in `<data-dir>/clients/` (aligned with `cmd/factory` `resolveDataDir` layout: `--data-dir` > `ACF_FACTORY_DATA_DIR` > `<executable-dir>/data`):
  - Creates `<data-dir>/clients/` with mode `0700` and writes pretty-printed indented JSON (`<id>.json`, mode `0600`) atomically via temp file + sync + rename.
  - `List` / `Get` inspect each saved profile's `root` health; if a saved `root` is missing, moved, renamed, replaced by a symlink, or on an unmounted disk, returns the profile flagged `Broken: true` with an actionable `BrokenReason` without failing to load other clients.
  - `Delete(id)` removes only `<data-dir>/clients/<id>.json` and does not touch any container engine volumes (`clients.md`).
- [ ] `go vet ./...`, `go test ./...`, and `sh acf/scripts/local-pipeline.sh` all pass cleanly.
- [ ] `session-sync` checked KB and metrics.

### Constraints
- **Bounded context purity (`clients.md`, `CODING_STANDARDS.md`):** `internal/clients` must never import `internal/runtime`, call the Docker Engine API, or start/stop containers or manage volumes.
- **Permission gate note:** `T-04` edits only `internal/clients` (no `runtime`, `egress`, `git-broker`, Dockerfiles, `go.mod`, or security test suite changes); requires Gabriel's ticket signoff before build.
- Follow `acf/rules/coding.md` and `acf-project/CODING_STANDARDS.md` (deep modules, KISS, YAGNI, fail closed).
- Use Go standard library only (`encoding/json`, `net`, `net/netip`, `os`, `path/filepath`, etc.) — zero third-party dependencies.
- **400-line budget & waiver:** Initially targeted <= 400 changed lines; Gabriel explicitly waived the 400-LOC cap on 2026-12-22 so `T-04` can include all fail-closed security validations (macOS APFS case-insensitivity, ancestor symlink canonicalization, non-canonical IPv4 filtering, mutex concurrency safety) and full unit test coverage in one cohesive `clients` ticket.
- Never write secret values, harness tokens, or API keys into client profile JSON files (`S-20`).

### Out of scope
- HTTP CRUD endpoints (`/api/clients`) in `cmd/factory` and Client UI screen (deferred to API/UI wiring in `T-18` or a dedicated follow-up ticket so `T-04` stays strictly in `clients` and under 400 LOC).
- Creating per-client container volumes, internal networks, or "delete client data" volume cleanup (`T-05`).
- Enforcing allowlists in the shared egress proxy (`T-06`).
- Storing or retrieving secret values in macOS Keychain / Linux secret service (`T-22`).
- Managing git worktrees or plain-folder snapshots (`T-08`, `T-37`).
- SQLite audit log writes (`T-16`).

### Test plan
- Unit tests (`go test ./...`) in `internal/clients` using isolated `t.TempDir()` directories and injected home/data-dir paths (no real `~/.ssh` or host home mutations):
  - **Valid lifecycle:** Create profile with defaults (`memory_mb=2048`, `service_memory_mb=512`, `require_blind_review=true`, `auto_approve_ticket_push=false`, SPIKE-01 harness default allowlists), verify pretty-printed `<data-dir>/clients/<id>.json` (`0600`), rename `name` while keeping immutable `id`, update allowlist/projects, and delete profile file.
  - **Immutable ID:** Reject invalid IDs (`../x`, `UPPER`, empty) and reject changing `id` when updating an existing profile.
  - **Root rejections:** Reject empty, relative, missing file/dir, `/`, user home directory, symlink root, root with symlinked parent component, `.ssh` directory, path inside `~/.ssh`, root containing a `.ssh` subdirectory/file, identical root to another client, root nested inside another client's root, root surrounding another client's root, and root identical to / nested in / surrounding `<data-dir>`.
  - **Allowlist & field rejections:** Reject empty allowlist, missing port, invalid port (`0`, `70000`), raw IPv4 (`1.2.3.4:443`), raw IPv6 (`[::1]:443`), `github.com:443`, `api.github.com:443`, `uploads.github.com:443`, invalid `default_harness`, invalid project kind, project path escaping root (`../other`), and non-positive caps.
  - **Broken-root detection:** Create valid profile, then move/remove its root (or swap it for a symlink); verify `Get`/`List` returns `Broken: true` with a clear `BrokenReason` while healthy sibling clients load normally.
  - **Malformed JSON isolation:** Confirm a corrupt file in `<data-dir>/clients/` reports a clear error without silently dropping or crashing.
- Run `sh acf/scripts/local-pipeline.sh` and confirm green exit.

### Owner
Gabriel (approved 2026-12-21)

### Definition of Ready check
- [x] Names one bounded context (`clients`) and its language file (`acf-project/kb/language/clients.md`).
- [x] Lists applicable decision records, domain terms, and C2 container.
- [x] Goal is two sentences.
- [x] Every DoD item is verifiable by test or reviewer.
- [x] Includes Out of scope and Test plan.
- [x] No open BP-1 risk applies to this ticket (`T-01` is Done).
- [x] Approved by Gabriel (2026-12-21).
