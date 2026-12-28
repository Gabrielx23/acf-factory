# Blueprint: BP-1 — ACF Factory Phase 1

- **Status:** Approved
- **Approver:** Gabriel (2026-12-21)
- **Source plan:** `acf-project/kb/raw/processed/software-factory-plan.md`
- **Architecture:** `[[c1-acf-factory]]`, `[[c2-acf-factory]]`
- **Charter & standards:** `acf-project/ACF_CHARTER.md`, `acf-project/CODING_STANDARDS.md`

## Scope

### Goal
Deliver Phase 1 of `acf-factory`: a portable single Go binary (`github.com/Gabrielx23/acf-factory`, `factory serve`) with an embedded React + TypeScript + Vite web UI bound strictly to `127.0.0.1` and editable factory data stored in a `data/` directory next to the executable (overridable via `--data-dir`, never mounted into sessions). Every agent session (`claude` or `agy`) runs in an ephemeral, hardened container seeing only one client root, that client's login volume, and a per-client allowlisted egress proxy, while remote `git`/`gh` commands run host-side through the git broker with human approval, ACF screens expose repo knowledge/decisions/blueprints/reviews under `acf/CONTRACT.md`, verification runs fully locally (`acf/scripts/local-pipeline.sh`, cross-family blind review, local metrics — no CI in Phase 1), and both git repos and plain folders are supported.

### Current state
- Greenfield repository scaffolded with ACF (`acf/`, `acf-project/`, root `AGENTS.md`).
- Confirmed KB (`acf-project/kb/INDEX.md`): 9 bounded-context language files (`clients`, `sessions`, `runtime`, `egress`, `git-broker`, `terminals`, `audit`, `acf`, `ui`), 14 Accepted ADRs (`ADR-001`–`ADR-014`), and confirmed `c1-acf-factory` and `c2-acf-factory` views.
- `acf-project/local-checks.sh` configured for Go, UI, and opt-in security tests (`ACF_RUN_SECURITY_TESTS=1`).
- No Go source (`go.mod`), UI source (`ui/`), Dockerfiles, or security test suite exist yet.

### Agreed kickoff conventions
- **Pipeline mode (Phase 1):** Fully local (`sh acf/scripts/local-pipeline.sh`); no GitHub Actions CI workflow in Phase 1.
- **Portable layout:** Factory runtime data (pretty-printed JSON client profiles, per-install auth token, SQLite DB, plain-folder snapshots) lives in `<executable-dir>/data/` by default, overridable via `--data-dir` (or `ACF_FACTORY_DATA_DIR`), and is never mounted into any session container (`S-25`).
- **Local HTTP hardening (`T-01`, `S-13`):** `factory serve` binds `127.0.0.1:7337` by default (`--addr`, refusing non-loopback addresses), generates a random per-install token (`0600`) in the data directory on first run, prints a clickable startup URL (`http://127.0.0.1:7337/?token=...`) that exchanges for an `HttpOnly; SameSite=Strict` cookie and redirects to `/` (also accepting `Authorization: Bearer <token>`), and validates `Origin` and `Host` headers on every request and WebSocket upgrade.
- **Ticket discipline:** Each ticket targets one bounded context, stays under 400 changed lines, includes tests for every DoD item, and respects `ACF_CHARTER.md` permission gates (`runtime`, `egress`, `git-broker`, Dockerfiles, security tests `S-01`–`S-25`, dependency manifests, lock files).
- **Ticket IDs:** Preserve the exact IDs from `software-factory-plan.md` (`T-01`–`T-11`, `T-14`–`T-37`, external `A-01`/`A-02`, security tests `S-01`–`S-25`; `T-12`/`T-13`, `S-12`, `S-17` are intentionally unused for plan traceability), plus `SPIKE-01` ahead of `T-03`.

## Work packages

### Slice 1 — Foundation, discovery, and container spike (Ready first)
1. **SPIKE-01** (`runtime`) — Verify Linux `arm64`/`amd64` container install commands, runtime deps, required API hosts, and pinned versions for `claude` and `agy` under non-root + read-only root. *(Done 2026-12-21: [SPIKE-01-harness-pinning.md](spikes/SPIKE-01-harness-pinning.md))*
2. **T-01** (`runtime`) — Go module (`github.com/Gabrielx23/acf-factory`) and `factory serve` listening strictly on `127.0.0.1`, executable-adjacent `data/` dir, per-install token auth, `Origin`/`Host` checks; green local pipeline. *(Done 2026-12-21: [T-01-go-module-and-factory-serve.md](tickets/T-01-go-module-and-factory-serve.md))*
3. **T-02** (`runtime`, *security-gated*) — Container engine discovery (Docker Desktop on macOS; Docker Engine rootful/rootless and Podman on Linux), Colima/OrbStack refusal, version/memory inspection, fake-socket tests. *(Done 2026-12-21: [T-02-engine-discovery.md](tickets/T-02-engine-discovery.md))*

### Slice 2 — Isolation core (Clients, volumes, egress, sessions)
4. **T-03** (`runtime`, *security-gated*) — Factory container layer (`claude`, `agy`, `git`/`gh` wrappers, localhost forwarder, non-root user) built on any devcontainer image for `arm64`/`amd64` with read-only root and pinned harness versions. *(Done 2026-12-22: [T-03-factory-container-layer.md](tickets/T-03-factory-container-layer.md))*
5. **T-04** (`clients`) — Client profile JSON schema with immutable id, root validation (reject home, `/`, symlinks, `.ssh`, identical/nested/overlapping roots), non-empty allowlist check, executable-adjacent `data/clients/` storage. *(Done 2026-12-22: [T-04-client-profiles.md](tickets/T-04-client-profiles.md))*
6. **T-05** (`runtime`, *security-gated*) — Idempotent per-client login volumes, package cache / platform-built overlay volumes, and internal-only networks. *(Done 2026-12-23: [T-05-per-client-resources.md](tickets/T-05-per-client-resources.md))*
7. **T-06** (`egress`, *security-gated*) — Shared egress proxy enforcing per-client `host:port` allowlists and proxy-side DNS resolution; blocks unlisted hosts, raw IPs, IPv6 escapes, and outside DNS (`S-05`, `S-06`). *(Done 2026-12-24: [T-06-egress-proxy.md](tickets/T-06-egress-proxy.md))*
8. **T-07a** (`runtime`, *security-gated*) — Hardened ephemeral session container start/stop/memory primitives and shared egress proxy container startup/network/control wiring in `internal/runtime` + `$HOME/.cache`/no-setuid Dockerfile hardening (`S-01`–`S-04`, `S-07`–`S-11`). *(Done; remediated 2026-12-26: [T-07a-session-runtime-and-egress-wiring.md](tickets/T-07a-session-runtime-and-egress-wiring.md))*
   **T-07b** (`sessions`, *security-gated*) — Ephemeral session lifecycle manager (`internal/sessions`) enforcing broken-profile checks, single-writer folder locks, max concurrent sessions, engine free-memory caps, and orchestration over `runtime`'s interface. *(Done; remediated 2026-12-26: [T-07b-session-lifecycle.md](tickets/T-07b-session-lifecycle.md))*
9. **T-08** (`sessions`) — Git worktree per ticket (`git worktree add`/remove inside client root with host git hooks/fsmonitor/sshCommand/filters off; refuses paths outside client root). *(Done; remediated 2026-12-26: [T-08-worktree-per-ticket.md](tickets/T-08-worktree-per-ticket.md))*

### Slice 3 — Terminals, UI shell, logins, and git broker
10. **T-09** (`terminals`) — Container TTY attachment, per-session WebSocket streaming (with token/`Origin`/`Host` checks), 10,000-line backend scrollback, resize reflow, output throttling, `xterm.js` WebGL view. *(Done; remediated 2026-12-26: [T-09-terminal-streaming.md](tickets/T-09-terminal-streaming.md))*
11. **T-10** (`ui`) — React + TypeScript + Vite SPA embedded in Go binary; Sessions screen with tabs, up to 4 split panes, drag rearrange, focus mode, responsive breakpoints (`1280px`/`768px`), identity frames, `Cmd+K`/`Ctrl+K` prefix. *(Done; remediated 2026-12-26: [T-10-ui-shell-and-panes.md](tickets/T-10-ui-shell-and-panes.md))*
12. **T-11** (`sessions`) — Harness login flow inside a client session for `claude` (`CLAUDE_CONFIG_DIR`) and `agy` (`~/.gemini`); token lands only in chosen login volume; shared-account warning + audit entry. *(Done; remediated 2026-12-26: [T-11-harness-login.md](tickets/T-11-harness-login.md))*
13. **T-14** (`git-broker`, *security-gated*) — Host-side git broker for reads (`fetch`, `pull`, `ls-remote`, allowlisted read-only `gh`) over per-session Unix socket + token, host git hooks off (`S-14`, `S-16`). *(Done; remediated 2026-12-26: [T-14-git-broker-reads.md](tickets/T-14-git-broker-reads.md))*
14. **T-15** (`git-broker`, *security-gated*) — Host-side git broker for writes (`push`, `gh pr create`, `gh pr comment`) with UI approval queue, optional ticket-branch push auto-approve, fast-forward and non-protected branch checks, merge permanently refused (`S-15`). *(Done; remediated 2026-12-26: [T-15-git-broker-writes.md](tickets/T-15-git-broker-writes.md))*
15. **T-16** (`audit`) — Append-only SQLite audit log in `<data-dir>` recording starts, stops, broker decisions, flips, restores, and warnings; read-only UI view. *(Done; remediated 2026-12-26: [T-16-audit-log.md](tickets/T-16-audit-log.md))*
16. **T-17** (`runtime`, *security-gated*) — Optional `docker compose up` deployment of factory + hardened socket proxy refusing privileged containers, mounts outside client roots, and unlabelled containers. *(Done; remediated 2026-12-26: [T-17-factory-in-docker.md](tickets/T-17-factory-in-docker.md))*
17. **T-18** (`ui`) — Overview, Client, and Settings screens in ACF flat yellow-and-ink style (`ADR-008`, `ADR-012`), passing contrast (>= 4.5:1) and keyboard/44px target checks. *(Done; remediated 2026-12-26: [T-18-ui-overview-client-settings.md](tickets/T-18-ui-overview-client-settings.md))*
18. **T-19** (`sessions`) — Crash/engine-restart recovery: find orphaned containers by label and remove them; mark sessions lost with one-click restart while keeping work on disk intact. *(Done; remediated 2026-12-26: [T-19-crash-recovery.md](tickets/T-19-crash-recovery.md))*

### Slice 4 — Dependencies, secrets, devcontainers, and compose stacks
19. **T-20** (`runtime`, *security-gated*) — Per-session service containers (Postgres, MySQL) on session private network with 512 MB default cap, optional per-client data volume, removed on session close (`S-18`). *(Done; remediated 2026-12-26: [T-20-service-containers.md](tickets/T-20-service-containers.md))*
20. **T-21** (`egress`, *security-gated*) — Plain TCP forwarding in egress proxy + in-session localhost forwarder for listed host ports and outside `host:port` dependencies (`S-19`). *(Done; remediated 2026-12-26: [T-21-plain-tcp-forwarding.md](tickets/T-21-plain-tcp-forwarding.md))*
21. **T-22** (`clients`) — Per-client secrets via macOS Keychain / Linux secret service injected as env vars at session start; never in profile, image, logs, or audit log (`S-20`). *(Done; remediated 2026-12-26: [T-22-client-secrets.md](tickets/T-22-client-secrets.md))*
22. **T-23** (`runtime`, *security-gated*) — Dev container builds via bundled official devcontainer CLI cached by config+harness hash; refuses/ignores host-reaching settings (`initializeCommand`, `privileged`, `capAdd`, extra `mounts`, `runArgs`, host network, Docker socket, DinD; `S-21`). *(Done; remediated 2026-12-26: [T-23-devcontainer-builds.md](tickets/T-23-devcontainer-builds.md))*
23. **T-24** (`sessions`) — One-off devcontainer setup session for repos lacking `.devcontainer/devcontainer.json`; user reviews and commits before use. *(Done; remediated 2026-12-26: [T-24-devcontainer-setup-session.md](tickets/T-24-devcontainer-setup-session.md))*
24. **T-25** (`runtime` / `git-broker`, *security-gated*) — Per-session Docker Compose stacks on private network refusing unsafe host mounts/privileges/Docker socket/unlisted host ports (`S-22`); service restart/rebuild via broker. *(Done; remediated 2026-12-26: [T-25-compose-stacks.md](tickets/T-25-compose-stacks.md))*

### Slice 5 — External ACF repo prerequisites (separate repo: `agentic-coding-framework`)
- **A-01** *(external ACF repo)* — Add `acf/CONTRACT.md` specifying per-`acf/VERSION` readable paths, frontmatter fields, statuses, and writable status-flip fields. *(Done 2026-12-26 in `agentic-coding-framework` `v0.2.5` commit `c956e75`, local tag)*
- **A-02** *(external ACF repo)* — Add standalone `grill-me` skill challenging one ADR question by question and recording the outcome. *(Done 2026-12-26 in `agentic-coding-framework` `v0.2.5` commit `c956e75`, local tag)*

### Slice 6 — Bundled ACF screens, local verification, and plain-folder projects
25. **T-26** (`acf`) — Bundle pinned ACF version; install/upgrade inside a client session container (`install.sh --source-dir` + `configure`); show repo ACF version. *(Done 2026-12-26: [T-26](tickets/T-26-bundled-acf-install-upgrade.md))*
26. **T-27** (`acf`) — Contract reader parsing `acf/CONTRACT.md` across ACF examples and this repo; unknown newer version shown read-only with warning; malformed files reported without crashing; live file-change refresh; path traversal/disallowed writes blocked (`S-23`). *(Done 2026-12-26: [T-27](tickets/T-27-acf-contract-reader.md))*
27. **T-28** (`ui`) — Knowledge screen: index, terms with status, C1/C2 views, raw inbox, session-sync drafts, safe note rendering (`S-24`), confirm/probe/ingest actions. *(Done 2026-12-26: [T-28](tickets/T-28-ui-knowledge-screen.md))*
28. **T-29a** (`acf`) — Contract-enforced, audited status flips (accept/reject/supersede ADR, confirm term) with stale-file conflict detection (`S-23`). *(Done 2026-12-26: [T-29a](tickets/T-29a-acf-status-flips.md))*
    **T-29b** (`ui`) — Decisions screen: ADR list + safe rendered preview, flip actions with conflict reload, Grill me launch. *(Done 2026-12-26: [T-29b](tickets/T-29b-ui-decisions-screen.md))*
29. **T-30** (`acf`) — Launch any ACF skill as a fixed-task session in the target repo and surface its result back on the initiating screen. *(Done 2026-12-26: [T-30](tickets/T-30-acf-skill-runs.md))*
30. **T-31** (`ui`) — Blueprints screen: tickets by state (repo, write scope, model, budget), Start ticket in worktree, Kickoff new blueprint. *(Done 2026-12-26: [T-31](tickets/T-31-ui-blueprints-screen.md))*
31. **T-32** (`ui`) — Pipelines and reviews screen: local pipeline steps/logs, blind review findings, metrics chart, history, retrospectives, cross-harness blind review trigger. *(Done 2026-12-26: [T-32](tickets/T-32-ui-pipelines-reviews-screen.md))*
32. **T-33** (`ui`) — Waiting-on-you inbox on Overview aggregating proposed ADRs, unconfirmed terms, review findings, raw files, git writes, blocked hosts, and broken profiles across all clients. *(Done 2026-12-26: [T-33](tickets/T-33-ui-waiting-on-you-inbox.md))*
33. **T-34** (`acf`) — Local pipeline runner executing `acf/scripts/local-pipeline.sh` inside the session container on demand, on ticket done, and before every push; step results/logs persisted. *(Done 2026-12-26: [T-34](tickets/T-34-local-pipeline-runner.md))*
34. **T-35** (`acf`) — Local blind review launching a fresh read-only session with the opposite harness (or `same-family` when only one is logged in), recording verdict/findings and one-click send to builder. *(Done 2026-12-26: [T-35](tickets/T-35-local-blind-review.md))*
35. **T-36a** (`acf`) — Local metrics via `acf/scripts/collect-metrics.sh --local` inside session container without guessing unreported values. *(Done 2026-12-26: [T-36a](tickets/T-36a-local-metrics.md))*
    **T-36b** (`git-broker`, *security-gated*) — Broker push gate requiring green pipeline + blind review `APPROVE` (unless review gate disabled in profile). *(Done 2026-12-26: [T-36b](tickets/T-36b-git-broker-push-gate.md))*
36. **T-37** (`sessions`) — Plain-folder (non-git) project support: private snapshots in `<data-dir>/snapshots/` at start/done (`S-25`), exclude list + size limit, snapshot diff for blind review, snapshot-bound verification results, logged undo restore, single-writer lock, automatic upgrade if folder becomes a git repo. *(Done 2026-12-26: [T-37](tickets/T-37-plain-folder-snapshots.md))*

### Security verification suite (grows incrementally across slices, *security-gated*)
- Automated tests `S-01`–`S-25` under `tests/security/` (build tag `security`, invoked via `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh`) run against a real container engine with two test clients (A and B) for both `claude` and `agy`.

## Dependencies
- `T-02` and `T-04` need `T-01`.
- `T-03` needs `SPIKE-01`.
- `T-05` needs `T-02` and `T-04`.
- `T-06` needs `T-05`.
- `T-07` needs `T-03`, `T-05`, and `T-06`.
- `T-08` needs `T-04`.
- `T-09` needs `T-07`; `T-10` needs `T-09`; `T-18` needs `T-10`.
- `T-11`, `T-16`, `T-17`, `T-19`, `T-20` need `T-07`.
- `T-14` needs `T-07` and `T-08`; `T-15` needs `T-14`.
- `T-21` needs `T-06` and `T-07`.
- `T-22` needs `T-04` and `T-07`.
- `T-23` needs `T-02` and `T-03`; `T-24` needs `T-23` and `T-07`.
- `T-25` needs `T-07` and `T-14`.
- `T-26` needs `T-07` and external `A-01`; `T-27` needs external `A-01`.
- `T-28` needs `T-27`; `T-29` needs `T-27` and external `A-02`; `T-30` needs `T-07` and `T-27`.
- `T-31` needs `T-27` and `T-08`; `T-32` needs `T-27` and `T-30`.
- `T-33` needs `T-28`, `T-29`, `T-32`, and `T-15`.
- `T-34` needs `T-07` and `T-26`; `T-35` needs `T-34` and `T-30`; `T-36` needs `T-34`, `T-35`, and `T-15`.
- `T-37` needs `T-07`, `T-34`, and `T-35`.

## Risk list

| Risk | Type | Applies to | Removal |
| --- | --- | --- | --- |
| ~~Exact Linux `arm64`/`amd64` container install commands, runtime deps, and pinned versions for `claude` and `agy` under non-root + read-only root~~ *(Resolved by SPIKE-01)*; residual: `agy` OAuth persistence in `~/.gemini` without Linux D-Bus/Secret Service, plus native `linux/amd64`, Alpine `claude doctor`/`ripgrep`, and `rootless Podman` volume UID checks | Technical unknown | `T-03`, `T-05`, `T-11` | Core install/pinning closed in [SPIKE-01](spikes/SPIKE-01-harness-pinning.md) (approved 2026-12-21); verify `agy login --no-browser` without D-Bus in `T-11` and remaining platform checks in `T-03`/`T-05` / Phase 1 exit gate |
| Pure-Go (`modernc.org/sqlite`) vs CGO SQLite driver trade-offs for single-binary cross-platform builds (`macOS arm64`, `Linux x86_64/arm64`) | Technical unknown | `T-16` | Quick spike or ADR before starting `T-16` |
| Packaging/bundling the official Node-based devcontainer CLI inside/alongside the single Go binary without exceeding 250 MB RAM footprint | Technical unknown | `T-23` | Spike before starting `T-23` |
| ~~`acf/CONTRACT.md` (`A-01`) and `grill-me` (`A-02`) live in the separate ACF repository and must be merged/tagged before ACF screen tickets start~~ *(Resolved 2026-12-26)* | External dependency | `T-26`–`T-36` | Authored and locally tagged `v0.2.5` (`c956e75`) in `agentic-coding-framework`; push to GitHub when ready |
| macOS Keychain and Linux secret service (`libsecret`/D-Bus) integration in Go without breaking headless/rootless Linux setups | Technical unknown | `T-22` | Spike before starting `T-22` |
| Egress proxy DNS + plain-TCP forwarding + in-session localhost forwarder interaction on rootless Podman vs Docker Desktop | Technical unknown | `T-06`, `T-21` | Integration verification on both Docker Desktop and rootless Podman during `T-06` and `T-21` |
| Multi-context tickets (~~`T-07`~~, `T-25`, ~~`T-29`~~, ~~`T-36`~~) could exceed the 400-LOC / single-bounded-context cap if not split cleanly | Scope risk | `T-25` (`T-07` resolved via `T-07a`/`T-07b`; `T-29` via `T-29a`/`T-29b`; `T-36` via `T-36a`/`T-36b`) | Split into strict single-context tickets (< 400 LOC) when readying each slice against Definition of Ready (`T-29` and `T-36` split on 2026-12-26) |

## Phase 1 Exit Gate
Verified on macOS Apple Silicon (Docker Desktop) per `[[ADR-020-phase1-macos-only]]` (Linux `x86_64`/`arm64` Docker Engine & rootless Podman deferred to `bp-2-linux-hardening.md`):
- [x] Automated security test suite (`S-01`–`S-25`) passes for both Claude Code and Antigravity sessions. *(macOS arm64 Docker Desktop: PASS 2026-12-27; Linux deferred to BP-2)*
- [x] Under 2 s from click to working terminal (image pre-built); keystroke to echo under 30 ms; factory + egress proxy under 250 MB RAM. *(macOS arm64 Docker Desktop: PASS 2026-12-26; Linux deferred to BP-2)*
- [ ] Two clients run side-by-side sessions on a 16 GB machine for a working day with zero cross-client access in the audit log. *(macOS arm64 smoke: PASS 2026-12-26; full working-day 2-client soak pending; Linux deferred to BP-2)*
- [x] A Node project with SQLite and a Java project with Postgres + Redis run their tests in sessions with no manual setup beyond the client profile. *(macOS arm64 Docker Desktop: PASS 2026-12-26; Postgres+Redis via per-session `compose.yaml` (`T-25`); `T-20` stays Postgres/MySQL only per Gabriel — no Redis/SQLite services; Linux deferred to BP-2)*
- [x] ACF screens display this repo and ACF's two examples accurately; accepting an ADR edits only its status line; Grill me and blind review launch as sessions from their buttons. *(macOS arm64 Docker Desktop: PASS 2026-12-26; ADR flip sets `status`, `approver`, `updated` in frontmatter; Linux deferred to BP-2)*
- [x] A git ticket completes build → local pipeline → cross-family local blind review → local metrics in `metrics.md` → approved push, with no CI. *(macOS arm64 Docker Desktop: PASS 2026-12-27 after 4 Gate 6 fixes; Linux deferred to BP-2)*
- [x] The same ticket flow passes in a plain folder without git (snapshot diff reviewed, pipeline & metrics run, clean start-snapshot restore). *(macOS arm64 Docker Desktop: PASS 2026-12-26; Linux deferred to BP-2)*

### macOS Apple Silicon (`arm64`, Docker Desktop `20.10.14`) — Verified 2026-12-27

| Gate | Status | Evidence |
| --- | --- | --- |
| 1. Security suite (`S-01`–`S-25`, `claude` & `agy`) | **PASS** | 17/17 top-level tests passed, 0 skips (`TestT03` all 8 subtests incl. `safe.directory`, `TestT07a` `harness-claude`/`harness-agy`/`S-09`, `S-05`/`S-06`, `S-13`–`S-25`, `T-05`, `SessionManagerLifecycle`). Note: temp empty `DOCKER_CONFIG` used to bypass hung `docker-credential-desktop`. |
| 2. Speed & RAM | **PASS** | Cold start (incl. egress proxy boot): **486 ms**. Warm click-to-echo: **468 ms**. Keystroke-to-echo (10x): **0.20 ms min / 17.00 ms median / 18.11 ms p95**. Combined RAM: **22.3 MiB** (`factory` RSS `20,336 KB` + egress `2.461 MiB`). |
| 3. 2-client isolation | **PASS (smoke)** | Concurrent `gate-a` / `gate-b` saw only their own canary (`sees_NO_B=true`, `sees_NO_A=true`), 0 cross-client audit events. Full working-day soak pending. |
| 4. Node+SQLite & Java+Postgres+Redis | **PASS** | `node:22-bookworm-slim` (`node:sqlite`): `NODE_SQLITE_PASS`. `eclipse-temurin:21-jdk-jammy` + Postgres 16 + Redis 7 via per-session `compose.yaml` (`T-25`): `JAVA_REDIS_PASS=ok-redis`, `JAVA_POSTGRES_PASS=42`. `T-20` stays Postgres/MySQL only. |
| 5. ACF screens, flip & launches | **PASS** | Loaded `acf-factory` (`ver="0.2.5"`, 9 lang, 18 ADR, 2 arch, 1 bp, 0 errs), `billing-service` (`ver="0.2.5"`, 1 lang, 1 ADR, 2 arch, 0 errs), `subscription-service` (`ver=""`, 1 lang, 1 ADR, 2 arch, 0 errs). ADR flip updated frontmatter `status`, `approver`, `updated` only. `grill-me` (`201`) & blind review (`agy`, `cross-family`) launched cleanly. |
| 6. Git ticket end-to-end (no CI) | **PASS** | After fixing relative worktree `gitdir` (`internal/sessions/worktree.go`), container system `safe.directory '*'` (`container/factory-layer/Dockerfile`), macOS egress-tunneled loopback git broker (`Accepted` `[[ADR-019-macos-git-broker-egress-tunnel]]`, approver Gabriel 2026-12-27), and broker `ContainerWorkDir: "/work"` (`internal/sessions/sessions.go`): worktree `dotgit="gitdir: ../../../repo/.git/worktrees/T-99"`, `git status` rc=0, commits, local metrics (`200`), pipeline (`passed`), blind review (`agy`, `cross-family`, `APPROVE`), `git push origin ticket/t-99` queued -> approved (`200`), bare remote SHA matched `61b41912a97fda160d28c2b7c0ead8572a0c91ce`, `broker.decision` audited. Blind-review remediation applied 2026-12-27. |
| 7. Plain-folder end-to-end (no git) | **PASS** | Start snapshot (`201`) -> edit -> done snapshot (`201`) -> diff (`-v1`/`+v2`) -> pipeline (`passed`) -> blind review (`agy`, `APPROVE`) -> local metrics (`has_local_row=true`) -> locked restore (`409`) -> stop -> restore (`200`, byte-for-byte `"v1\n"`, audited). |

<!-- Based on the Agentic Coding Framework by Gabriel Slawski (CC BY 4.0) -->

<!-- acf-metrics
job_type: build-from-spec
scope: BP-1 Slices 5-6 + Gate 6 macOS fixes and blind-review remediation (ADR-019 accepted)
tokens_used: unmetered
cost_usd: unmetered
budget_usd: unmetered
rework_cycles: 3
first_pass_approved: false
-->
