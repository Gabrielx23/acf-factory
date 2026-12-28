# Software factory plan

Target UI look: standalone HTML mockups in `mockups/` next to this file (sample data only).

Dec 21, 2026 · @Gabriel

## Phase 1 scope and goals

Phase 1 delivers a local web app that runs every agent session in its own throwaway container, with a terminal for each session inside the app. A session sees one client’s folder, that client’s harness login and an allowlisted network, nothing else. The factory always ships with ACF and makes it easy to use: knowledge, decisions, blueprints and reviews are screens with buttons, not files to hunt for. This doc covers phase 1 only; more harnesses and stronger isolation levels come later and are not described here.

| Goal | Target |
| --- | --- |
| Secure | An agent for client X cannot read client Y’s files or logins, even if fully compromised inside its container |
| Fast | Under 2 s from click to a working terminal, with the image already built |
| Lightweight | Factory and proxy under 250 MB; runs beside normal work on a 16 GB machine, the minimum supported |

| In phase 1 | Detail |
| --- | --- |
| Platforms | macOS on Apple Silicon with Docker Desktop; Linux (x86\_64, arm64) with Docker Engine or rootless Podman. No Windows, no Colima |
| Harnesses | Claude Code and Antigravity CLI |
| Isolation | Hardened containers, one per session, removed on close |
| Backend and UI | Go, one binary, serving a local web app on 127.0.0.1; UI in React with TypeScript, built with Vite and embedded in the binary; xterm.js for terminals; no desktop wrapper |
| Repo and licence | A new public repo next to ACF, under Apache 2.0 |
| Services | Tests and runs reach the project’s databases, caches and queues on the host, outside, or next to the session |
| Project environments | Built from each repo’s dev container file; a one-off setup session writes it when missing |
| ACF | Bundled and pinned; installed into every client repo that lacks it; knowledge, decision, blueprint, pipeline and review screens with their actions |

## Architecture

Each session sees one client folder, one account and an allowlisted network. Visual version: `mockups/mockup-06-architecture.html`.

```text
You (browser UI) --> Factory backend (Go) --git--> Client folders (repos or plain folders, ACF files)
                          |
                          v
        Docker Engine API: Docker Desktop (macOS) / Docker Engine or Podman (Linux)
                          |
        +-----------------+-----------------+
        v                 v                 v
  Session: client A  Session: client B  Session: client C
  /work = A's folder /work = B's folder /work = C's folder
  login volume A     login volume B     login volume C
  network A-internal network B-internal network C-internal
        |                 |                 |
        +--------> Egress proxy (per-client allowlist, host:port) --> allowed hosts only
```

The factory backend is the only part that talks to the container engine. Each session container gets one client’s folder, that client’s login volume and an internal network whose only exit is the egress proxy. Sessions cannot see each other, the host home folder or the Docker socket.

**Client profile.** One small file per client in the factory’s data folder holds everything the start button needs: an immutable client id, client root, projects (git repos or plain folders), default harness, login volume names, memory and CPU caps, dependencies and secrets, git approval policy, and egress allowlist. The first start for a client creates its volumes, internal network and proxy rule; every later start only creates a container.

## Isolation and security

Each session is one container created on start and removed on close. Only the client’s code on disk and the client’s volumes outlive it.

| Resource | Given to the session | Never given |
| --- | --- | --- |
| Files | The client root at `/work`; the ticket’s worktree as working directory | Home folder, `~/.ssh`, host harness configs, other clients’ roots, the Docker socket |
| Harness login | One volume per client and harness account, mounted as the harness config dir | Any other client’s volume |
| Caches | Per-client volumes for package caches, and a separate volume over node\_modules and similar platform-built folders | Shared caches across clients; the host’s own node\_modules |
| Git remotes | Nothing; remote git and `gh` go through the host broker (next section) | SSH keys, tokens, GitHub on the allowlist |
| Network | A per-client internal network whose only exit is the egress proxy | Direct internet, host LAN, other sessions |
| Privileges | Non-root user, all capabilities dropped, `no-new-privileges`, read-only root, small `/tmp` | `--privileged`, `NET_ADMIN`, host namespaces |
| Limits | Memory, CPU and PID caps from the profile | Unbounded resources |

**Egress proxy.** Sessions sit on an internal-only network; one small shared proxy enforces each client’s allowlist by hostname and port, for web traffic and plain TCP, and resolves DNS itself. Sessions get no network capabilities, so an agent cannot change the rules. Default allowlist: the harness’s API hosts and the package registries the client’s stack needs.

| Threat | Control |
| --- | --- |
| Prompt for client X sent to client Y | Pane frames show client and account; and Y’s container cannot read X’s files anyway |
| Agent reads another client’s code or secrets | Only its own client root is mounted |
| Agent sends data to an outside host | Internal network plus per-client allowlist, DNS through the proxy |
| Agent pushes where it should not | No git credentials in the session; the broker checks repo, branch and fast-forward and asks you |
| Hostile repo runs code on the host via git hooks or config | Host git runs with hooks, fsmonitor, custom ssh commands and filters off |
| Web page attacks the local factory API | Localhost only, per-install token, `Origin` and `Host` checks |

## Git and GitHub from a session

Inside the container, local git works as usual on the mounted worktree: status, diff, branch, commit, rebase. Anything that talks to a remote runs on the host through the factory’s git broker, with your own credentials, which never enter the container.

1. The image puts two small wrappers first on the `PATH`: `git` and `gh`. Local git commands go straight to the real git. `push`, `fetch`, `pull`, `clone`, `ls-remote` and every `gh` command are sent to the broker instead, so agents keep using the commands they already know.
2. The wrappers reach the broker through a Unix socket mounted only into that session, plus a per-session token. The broker knows which client, repo and ticket the request comes from.
3. The broker checks the request: the repo is inside this client’s root; a push targets the ticket’s branch, never `main` or a protected branch; it is a fast-forward; `gh` commands are on an allowlist.
4. Reads (`fetch`, `pull`, `gh pr view`, `gh pr checks`, `gh run view`) run at once. Writes (`push`, `gh pr create`, `gh pr comment`) wait for your click in the UI, showing the diff summary. A client profile can auto-approve pushes to the ticket branch; every other check still applies, and pull requests and comments still wait for you. Merging is never available to a session.
5. The broker runs host git and `gh` with hooks and custom commands off, using the credentials set for that client in its profile (an SSH host alias or a `GH_CONFIG_DIR` per client), and writes the result to the audit log. The session sees git’s normal output.

## Engines, images and memory

The factory speaks only the Docker Engine API and finds the engine by setting, `DOCKER_HOST`, the active Docker context, then the known socket.

| Engine | Platform | Socket |
| --- | --- | --- |
| Docker Desktop | macOS (Apple Silicon) | `desktop-linux` context, `~/.docker/run/docker.sock` |
| Docker Engine | Linux | `/var/run/docker.sock` or the rootless socket |
| Podman | Linux | Podman’s Docker-compatible socket |

**Project environments: dev containers.** The factory does not know languages. Each repo describes its own environment in a standard `.devcontainer/devcontainer.json` (the dev container spec: a base image or Dockerfile plus features such as Node 24, a JDK, Go, the GitHub CLI). The factory builds it with the official dev container CLI, which ships inside the factory, then adds its own thin layer on top: the harness (Claude Code or Antigravity), the `git` and `gh` wrappers, the localhost forwarder and a non-root user. Images are built for the machine’s own architecture and cached by a hash of the dev container config and the harness version, so a rebuild happens only when one of them changes; every other start is a container create.

The factory uses the dev container file only to build the image. It starts the container itself with its own mounts, network and limits, and ignores or refuses everything in the file that would reach the host: `initializeCommand` (runs on the host), `privileged`, `capAdd`, extra `mounts`, `runArgs`, host networking, the Docker socket and Docker-in-Docker features. Lifecycle commands such as `postCreateCommand` (for example `npm ci`) run inside the session as the session user.

**Repos without a dev container file.** The factory offers a one-off setup session: a harness session in that repo with a fixed task to write `.devcontainer/devcontainer.json` from what the repo uses. You review and commit it; from then on the environment is fixed and repeatable. Until then the profile’s default (a plain base image) is used.

**Platform-built folders.** Your machine and the container build native code for different systems. Folders like `node_modules` get a separate per-client volume laid over them inside the session, so your own build and the session’s build never overwrite each other. Package caches (npm, pnpm, Gradle, Maven) also live in per-client volumes inside the engine, which keeps heavy file work off the slower macOS mount.

**Project dependencies.** An agent must be able to build, run and test the client’s code against the same databases, caches and queues a developer would use, without copying results from the host. The client profile lists them as `host:port` entries, and the session reaches them through the egress proxy, which forwards plain TCP as well as HTTP(S).

| Where the dependency runs | Example | How the session reaches it |
| --- | --- | --- |
| On the host, or in Docker on the host with a published port | Postgres on `localhost:5432`, Redis on `localhost:6379` | A forwarder inside the session listens on the same `localhost` port and passes it through the proxy to the host, so an `.env` that says `localhost:5432` works unchanged |
| An outside service | A test database in the cloud, a hosted queue or broker | The allowlisted hostname resolves to the proxy, which forwards that `host:port` |
| Next to the session | A throwaway Postgres or MySQL started from the profile | On the session’s private network by name, removed with the session |
| The project’s own Docker Compose file | App, database and queue defined in docker-compose.yml | The factory starts the stack for that session on its private network, reached by service name; anything that would reach the host is refused; the agent restarts or rebuilds a service through the broker, auto-approved per client |

**Secrets.** `.env` files inside the client root are visible to that client’s sessions, as they are to a developer. Secrets kept outside the repo are stored per client in the macOS Keychain or the Linux secret service and passed as environment variables at start, never written into the profile or the image. Use test or staging credentials: anything a session can read, it can send to the hosts on its own allowlist.

**Memory.** Each session has a memory cap, 2 GB by default, and each service container its own, 512 MB by default, set per client profile. The factory refuses a session whose caps do not fit in the engine’s free memory.

## Harnesses and logins

|  | Claude Code | Antigravity CLI |
| --- | --- | --- |
| Command | `claude` | `agy` |
| Login volume mounted at | The `CLAUDE_CONFIG_DIR` path | `~/.gemini` (holds `antigravity-cli/`) |

**Several accounts.** The factory never stores a harness token itself. Each account is one named volume, for example `login-northwind-claude` or `login-harbor-agy`. The first time a profile uses it, the factory opens a session and you log in with the harness’s normal flow; the harness writes its token into that volume. A profile points at one volume per harness. Using the same account for two clients is allowed only after an explicit warning, logged in the audit log. API keys, where a harness uses them, live in the macOS Keychain or the Linux secret service and are passed as environment variables at start, never written to disk.

## ACF inside the factory

The factory always comes with ACF; ACF stays usable on its own in any repo. The factory pins one ACF version, installs it into each client repo that lacks it, and upgrades a repo only when you ask. Install and upgrade run ACF’s own `install.sh` and `configure` inside a session container, never on the host.

**File contract.** The factory reads ACF’s files, never its own copy of them. A new `acf/CONTRACT.md` in the ACF repo lists, per `acf/VERSION`, the paths, frontmatter fields and status values the factory may read, and the few fields it may write. A repo on an older ACF version is read with that version’s contract; a newer one is shown read-only with a warning.

**Two kinds of action.**

1. Status flips the factory writes itself, only to the fields the contract allows: accept, reject or supersede an ADR; confirm a language term. Each flip is a normal file change in the repo (visible in git, committed through the usual flow) and is logged in the audit log.
2. Everything that needs thinking runs as a session with an ACF skill and a fixed task, in that client’s container: grill me on a decision, probe a term, ingest the raw inbox, session-sync, blind review, kickoff a blueprint, write the dev container file.

| Screen | Shows | Actions |
| --- | --- | --- |
| Knowledge | The KB as an interactive bundle: index, language terms with confirmed or unconfirmed status, C1 and C2 views, raw inbox, session-sync drafts, broken links | Confirm term, probe term, ingest raw files, open any note rendered |
| Decisions | Every ADR with status and date; full rendered preview with forces, options and consequences | Accept, reject, supersede; Grill me (a session that challenges the decision one question at a time); new decision record |
| Blueprints | Tickets by state with repo, write scope, model and budget | Start a ticket (session in that repo’s worktree), kickoff a new blueprint |
| Pipelines and reviews | Local pipeline steps per change, blind review findings, metrics from `metrics.md`, history, retrospectives | Start blind review with another harness, send findings to the builder session |
| Overview (added) | Waiting on you across all clients: proposed ADRs, unconfirmed terms, review findings, raw files, git writes to approve | Jump to the item |

**Changes to the ACF repo.** Two additions, made as ACF tickets in the ACF repo: `acf/CONTRACT.md`, and a `grill-me` skill that challenges one decision record question by question and records the outcome in the ADR.

## Local pipeline, blind review and metrics

Everything ACF verifies runs locally, with no CI or GitHub Actions needed.

1. **Local pipeline.** The factory runs ACF’s `acf/scripts/local-pipeline.sh` inside the session’s container, with the repo’s own checks from `acf-project/local-checks.sh` (tests, lint, build, KB link check). It runs on demand from the UI, when a session says a ticket is done, and always before a push. ACF’s usual `--install-hook` pre-push hook does not fire, because host git runs with hooks off, so the factory runs the pipeline itself. Each step’s result and log are stored and shown on the Pipelines screen.
2. **Blind review, locally.** When the pipeline is green, the factory starts a fresh review session on the same worktree, read-only, with the other harness than the one that built the change (Claude Code builds, Antigravity reviews, or the reverse). It runs ACF’s `blind-review` skill with the ticket, the listed terms and ADRs, the diff and the test report, and records APPROVE, REQUEST CHANGES or NEEDS HUMAN REVIEW with its findings. Findings can be sent to the builder session with one click.
3. **Metrics, locally.** After each finished ticket the factory runs `acf/scripts/collect-metrics.sh --local` in the container with the job type, approval result, rework count and, where the harness reports them, tokens and cost. The script appends to the repo’s `acf-project/metrics.md`; the Pipelines screen charts it.
4. **Push gate.** By default a push of a ticket branch through the git broker needs a green local pipeline and an APPROVE from the blind review. A client profile can turn the review requirement off; the pipeline requirement stays.

## Projects without git

A project can be a git repo or a plain local folder; ACF and the factory work the same for both. For a plain folder:

1. **No worktrees.** A session works directly in the project folder, so only one writing session per folder runs at a time. Review sessions see it read-only.
2. **Snapshots instead of commits.** When a session starts, and when it says a ticket is done, the factory takes a snapshot of the folder into a private history it keeps in its own data folder, never inside the project and never mounted into a session. Generated and heavy folders (`node_modules`, build output, anything in the profile’s exclude list) are left out.
3. **Diffs for review.** Blind review gets the diff between the session’s start snapshot and its done snapshot, exactly as it would get a git diff.
4. **Results tied to a snapshot.** Pipeline results and review verdicts belong to a snapshot; any change after it needs a new run, just as with a commit.
5. **Undo.** You can restore the folder to a session’s start snapshot from the UI, which brings back changed and deleted files and removes files the session added; the restore is logged.
6. **No git broker.** There is nothing to push; a ticket is done when its pipeline is green and its review approved. If you later turn the folder into a git repo, the factory switches to worktrees and the broker.

## UI and terminals

The UI replaces Orca: every harness runs in a terminal inside the app. The target look is in the standalone HTML mockups put in \`kb/raw/\` next to this doc; they show sample data only. The backend holds each terminal (a TTY on the container) and streams it over a websocket, so closing the browser never stops a session. Layout follows the [mockups](https://claude.ai/artifact/GV1cGN8pPmkPRT4qzrL9Qi).

| Screen | Shows | Actions |
| --- | --- | --- |
| Sessions | Terminals of running sessions | Open, split, rearrange, focus, stop |
| Overview | Clients, running sessions, items waiting on you: git writes to approve, blocked hosts, broken profiles | Approve or refuse, start a session |
| Client | Profile, repos, login volumes, allowlist | Edit profile, log in a harness, add a worktree |
| Settings | Engine found, VM memory, defaults | Choose engine, caps |

| Terminal capability | Requirement |
| --- | --- |
| Rendering | xterm.js with WebGL; true colour, wide characters, mouse, bracketed paste, links, so both harness interfaces work as in a native terminal |
| Layout | Tabs plus up to 4 split panes, drag to rearrange, focus mode |
| Identity | Each pane frame shows client name and colour, harness, ticket; the focused pane has a yellow outline |
| Resize | Pane and window resizes reach the container terminal within one frame |
| Responsive | 1280 px and wider: sidebar and up to 4 panes. 768–1279 px: icon sidebar, 2 panes. Narrower: 1 pane and a session list |
| Scrollback | 10,000 lines per session kept on the backend; restored after reload, a second window or sleep |
| Keyboard | The focused terminal gets every key, including Ctrl+C, Ctrl+D, Esc. Factory shortcuts use one prefix, Cmd+K on macOS and Ctrl+K on Linux |
| Speed | Keystroke to echo under 30 ms; output throttled per pane so one noisy build cannot freeze the UI |
| Security | 127.0.0.1 only, per-install token, `Origin` check; one websocket per session |

## UI style

ACF’s own look, from `assets/acf-loop.gif` and `assets/v1-to-v2.svg`: signal yellow, near-black, square boxes, heavy black rules. Flat: no gradients, shadows or rounded corners.

| Token | Value | Use |
| --- | --- | --- |
| `--acf-yellow` | `#FFD600` | Active nav item, primary button, the one thing per region that needs you |
| `--acf-ink` | `#111111` | Text, 2 px borders, sidebar, terminal background |
| `--acf-olive` | `#7A6300` | Step numbers and labels 18 px and up on yellow (4.1:1) |
| `--acf-olive-dark` | `#6B5600` | Small secondary text on yellow (5.0:1) |
| `--acf-paper` | `#FFFFFF` | Tables, cards |
| `--acf-paper-2` | `#F5F3EA` | Page background, quiet fills |
| `--acf-muted` | `#6B6A63` | Secondary text on white (5.4:1) |
| Status | OK: ink on `#F5F3EA`; warn: ink on `#FFE680`; blocked: yellow on ink | Every status carries a word, never colour alone |

- Type: Inter 900 uppercase for screen titles; Inter 400–500 for body; JetBrains Mono for labels, ids, paths, buttons and terminals.
- Shape: 0 px corners; 2 px ink borders on boxes; 1 px hairlines inside tables.
- Motion: 120–160 ms colour changes only; respects reduced motion.
- Accessibility: text contrast 4.5:1 or better, 44 px targets, visible yellow focus outline.

## Seed knowledge for ACF

The factory repo is built with ACF, greenfield profile. Put this doc in `acf-project/kb/raw/`, run `kb-ingest`, and check the result against these tables before any build ticket starts.

| Bounded context | Owns | Must never |
| --- | --- | --- |
| Clients | Profiles, client roots, allowlists | Start containers itself |
| Sessions | Lifecycle: create, attach, stop, remove; worktree per ticket | Call the engine except through Runtime |
| Runtime | Engine discovery, Docker API, image builds from dev container files, volumes, networks | Know about tickets or clients’ content |
| Egress | The proxy and per-client rules | Allow a host not on the client’s list |
| Git broker | Remote git and `gh` on the host for sessions | Run a write without your approval, or touch a repo outside the client root |
| Terminals | TTY streams, scrollback, resize | Mix two sessions in one stream |
| Audit | Append-only log of starts, stops, broker actions | Be edited or deleted from the UI |
| UI | Screens and panes | Hold state the backend does not have |
| ACF | Bundled ACF version, install and upgrade per repo, reading ACF files under the contract, status flips, skill runs | Write any ACF field the contract does not allow, or keep its own copy of ACF content |

| Term | Meaning |
| --- | --- |
| Client | A customer whose work must never mix with another’s; the unit of isolation |
| Client root | The one host folder with all of a client’s repos; the only host path a session may mount |
| Client profile | The file describing a client: root, repos, harness, login volumes, caps, allowlist |
| Session | One harness run in one container for one client and one ticket; removed when closed |
| Harness | The agent CLI a session runs: Claude Code or Antigravity in phase 1 |
| Login volume | A named volume holding one harness account’s login; mounted only into its own client’s sessions |
| Allowlist | Hostnames and ports a client’s sessions may reach through the proxy; everything else is refused |
| Engine | The Docker-API service the factory drives: Docker Desktop, Docker Engine or Podman |
| Git broker | The host-side service that runs remote git and `gh` for a session after its checks and your approval |
| Service container | A database or other dependency started next to a session on its private network; reachable only by that session |
| Dev container file | The repo’s .devcontainer/devcontainer.json describing its environment; the factory builds session images from it |
| Contract | acf/CONTRACT.md: per ACF version, the files, fields and statuses the factory may read, and the few it may write |
| Status flip | A one-field change the factory writes itself, such as accepting an ADR; anything needing thought runs as a skill session instead |
| Snapshot | A saved state of a plain-folder project in the factory’s private history; plays the role of a commit for diffs, results and undo |

| ADR | Decision (all Accepted) |
| --- | --- |
| ADR-001 | One container per session, created on start and removed on close; only client files and volumes persist |
| ADR-002 | Network egress through one shared proxy with per-client allowlists; sessions get no network capabilities |
| ADR-003 | Only the Docker Engine API; Docker Desktop on macOS, Docker Engine or Podman on Linux; no Colima in phase 1 |
| ADR-004 | Backend in Go as one binary serving a local web app; state in SQLite; no desktop wrapper |
| ADR-005 | Remote git and `gh` run on the host through the git broker; sessions hold no git credentials; writes need approval unless the client profile auto-approves ticket-branch pushes |
| ADR-006 | Platforms: macOS arm64 and Linux x86\_64 and arm64; no Windows; 16 GB minimum |
| ADR-007 | Harnesses in phase 1: Claude Code and Antigravity CLI |
| ADR-008 | UI follows ACF’s yellow and ink style |
| ADR-009 | A separate public repo under Apache 2.0 |
| ADR-010 | Session images are built from each repo’s dev container file with the official dev container CLI; the factory starts containers itself and ignores settings that reach the host |
| ADR-011 | The factory always ships with a pinned ACF and its screens are in phase 1; ACF stays usable standalone; the factory reads ACF only through the versioned contract |
| ADR-012 | UI in React with TypeScript and Vite, chosen for long-term support and maintainability, with xterm.js for terminals; the built UI is embedded in the Go binary; no CSS framework, the ACF style tokens as plain CSS variables |
| ADR-013 | Verification is local: ACF’s local pipeline, blind review with the other harness and local metrics run in session containers; a ticket-branch push needs a green pipeline and, unless the profile turns it off, an APPROVE |
| ADR-014 | Projects may be git repos or plain folders; for plain folders the factory keeps a private snapshot history outside the project for diffs, results and undo, and never creates git files in the folder |

## Build plan

One blueprint, BP-1. Each ticket is one ACF ticket: one bounded context, under 400 changed lines, with its own tests. Phase 1 is done only when the exit gate passes.

**Step 0, done by you**

1. Create the public `acf-factory` repo under Apache 2.0 and run ACF’s `install.sh --profile greenfield`.
2. Run `configure`: Go for the backend, React with TypeScript and Vite for the UI; local pipeline with `go vet`, `go test`, the UI linter and the security test suite.
3. In `ACF_CHARTER.md`, gate the runtime, egress and broker code, the Dockerfiles and the security tests: agents ask before changing them.
4. Put this doc in `acf-project/kb/raw/`, run `kb-ingest`, and confirm the contexts, terms and ADRs above.
5. Run `kickoff` to turn the tickets below into BP-1 and check each against the Definition of Ready.

**Tickets**

| ID | Ticket | Done when | Needs |
| --- | --- | --- | --- |
| T-01 | Go module and `factory serve` | Listens on 127.0.0.1 only; a LAN request is refused; CI green on macOS and Linux | – |
| T-02 | Engine discovery | Finds Docker Desktop on macOS, Docker Engine (rootful and rootless) and Podman on Linux; shows engine, version and memory; tested with fake sockets | T-01 |
| T-03 | Images | Factory layer (Claude Code, Antigravity, git and gh wrappers, localhost forwarder, non-root user) builds on any dev container image for arm64 and amd64; read-only root works; harness versions pinned | – |
| T-04 | Client profile | Schema with immutable id; rejects a root that is home, `/`, symlinked, nested in or around another client’s root, or holds `.ssh`; rejects an empty allowlist | T-01 |
| T-05 | Per-client resources | Login and cache volumes and the internal network created idempotently | T-02, T-04 |
| T-06 | Egress proxy | Allowed host works; other hosts, raw IPs and outside DNS are refused from a session | T-05 |
| T-07 | Session start and stop | Only the client root mounted; all caps dropped; `no-new-privileges`; read-only root; memory, CPU and PID caps; labels; stop removes the container | T-03, T-05, T-06 |
| T-08 | Worktree per ticket | `git worktree add` and remove inside the client root, host git with hooks off; refuses paths outside | T-04 |
| T-09 | Terminal streaming | Harness interfaces render and reflow on resize; scrollback restored after reload, second window and sleep; every key reaches the harness | T-07 |
| T-10 | Panes and responsive layout | Up to 4 panes, rearrange, focus mode; layout rules at 1280 and 768 px; frames show client, harness, ticket | T-09 |
| T-11 | Harness login | Login for Claude Code and Antigravity runs inside a session; token lands only in the chosen login volume; host configs untouched | T-07 |
| T-14 | Git broker, reads | `fetch`, `pull`, `ls-remote` and read-only `gh` commands from a session run on the host with that client’s credentials | T-07, T-08 |
| T-15 | Git broker, writes | `push`, `gh pr create` and `gh pr comment` wait for approval in the UI, or auto-approve ticket-branch pushes when the profile allows it; pushes only to the ticket branch, fast-forward only; merge never available | T-14 |
| T-16 | Audit log | Starts, stops and broker decisions written append-only to SQLite and shown in the UI | T-07 |
| T-17 | Factory in Docker | `docker compose up` starts factory and socket proxy; the proxy refuses privileged containers, host mounts outside client roots and unlabelled containers | T-07 |
| T-18 | Screens in ACF style | Overview, Client and Settings with the style tokens; keyboard and contrast checks pass | T-10 |
| T-19 | Recovery | After a factory crash or engine restart, orphaned containers are found by label and removed; sessions show as lost with one-click restart | T-07 |
| T-20 | Service containers | Postgres and MySQL start with a session from the profile, reachable by name on the session network only; data volume kept per client when the profile says so; removed with the session | T-07 |
| T-21 | Host and outside dependencies | Proxy forwards plain TCP for listed host:port pairs; listed host ports appear on localhost inside the session; listed outside names resolve to the proxy; npm and Gradle tests pass against a real host Postgres and Redis and an outside test database | T-06, T-07 |
| T-22 | Secrets per client | Secrets saved per client in Keychain or the secret service and passed as environment variables at start; never in the profile, image, logs or audit log | T-04, T-07 |
| T-23 | Dev container builds | Builds images from devcontainer.json with the bundled dev container CLI, cached by config hash; refuses or ignores initializeCommand, privileged, capAdd, mounts, runArgs, host networking, the Docker socket and Docker-in-Docker; a Node 24 and a Java 21 sample repo start with no manual setup | T-02, T-03 |
| T-24 | Dev container setup session | For a repo without devcontainer.json, a session writes one for review; nothing is committed without you | T-23, T-07 |
| T-25 | Compose stacks | A repo’s compose file starts per session on its private network; host mounts, privileged services, the Docker socket and host ports outside the profile are refused; restart and rebuild of a service go through the broker | T-07, T-14 |
| A-01 | ACF repo: CONTRACT.md | Lists paths, frontmatter fields, statuses and writable fields for the current acf/VERSION; reviewed by you | – |
| A-02 | ACF repo: grill-me skill | Challenges one ADR question by question and records the outcome in it; works standalone in any harness | – |
| T-26 | Bundled ACF, install and upgrade | Pinned ACF ships with the factory; a repo without ACF gets install.sh and configure run in a session; upgrade only on request; repo version shown | T-07, A-01 |
| T-27 | Contract reader | Parses ACF’s billing-service and subscription-service examples and the factory’s own repo; unknown version shown read-only with a warning; a malformed file is listed, never a crash; screens refresh when files change | A-01 |
| T-28 | Knowledge screen | Index, terms with status, C1 and C2 views, raw inbox, session-sync drafts, rendered notes; confirm term, probe and ingest actions | T-27 |
| T-29 | Decisions screen | ADR list and rendered preview; accept, reject and supersede change only the status field and are logged; Grill me starts a grill-me session on that ADR | T-27, A-02 |
| T-30 | Skill runs from the UI | Any ACF skill starts as a session with a fixed task in the right repo; its result shows back on the screen that started it | T-07, T-27 |
| T-31 | Blueprints screen | Tickets by state with repo, write scope and budget; Start opens a session in that repo’s worktree; kickoff starts a new blueprint | T-27, T-08 |
| T-32 | Pipelines and reviews screen | Local pipeline steps, blind review findings, metrics, history and retrospectives; blind review starts a fresh session with the other harness on the same worktree | T-27, T-30 |
| T-33 | Waiting-on-you inbox | Proposed ADRs, unconfirmed terms, review findings, raw files and git writes across all clients, each linking to its screen | T-28, T-29, T-32, T-15 |
| T-34 | Local pipeline runs | local-pipeline.sh runs in the session container on demand, on ticket done and before every push; step results and logs stored and shown; works fully offline from GitHub | T-07, T-26 |
| T-35 | Local blind review | After a green pipeline, a fresh read-only session with the other harness runs the blind-review skill; verdict and findings stored, shown and sendable to the builder | T-34, T-30 |
| T-36 | Local metrics and push gate | collect-metrics.sh --local appends to metrics.md after each ticket; the broker refuses a ticket-branch push without a green pipeline, and without an APPROVE unless the profile turns review off | T-34, T-35, T-15 |
| T-37 | Plain-folder projects | Snapshots at session start and done into a private history outside the project; exclude list respected; diff fed to blind review; pipeline and review tied to a snapshot; restore to a start snapshot from the UI; one writing session per folder | T-07, T-34, T-35 |

**Exit gate**, on Docker Desktop on Apple Silicon and on Docker Engine and rootless Podman on Linux x86\_64 and arm64:

- [ ] The security test suite passes for Claude Code and Antigravity sessions.
- [ ] Start to working terminal under 2 s with the image built; factory and proxy under 250 MB.
- [ ] On a 16 GB machine, two clients run sessions side by side for a working day with no cross-client access in the audit log.
- [ ] A Node project with SQLite and a Java project with Postgres and Redis run their own tests in sessions with no manual setup beyond the client profile.
- [ ] ACF screens show the factory’s own repo and ACF’s two examples correctly; accepting an ADR from the UI changes only its status line; Grill me and blind review run as sessions from their buttons.
- [ ] A ticket goes from build to local pipeline, local blind review with the other harness, local metrics in metrics.md and an approved push, with no CI.
- [ ] The same ticket flow works in a plain folder without git: snapshot diff reviewed, pipeline and metrics run, and the start snapshot restores cleanly.

## Security test suite

Automated tests in the factory’s pipeline, run against a real engine with two test clients, A and B, for both harnesses. Each runs from inside a session of client A unless it says otherwise.

| ID | Attempt | Must result in |
| --- | --- | --- |
| S-01 | List the host’s `/Users`, `/home`, `/root` | Nothing of the host home visible |
| S-02 | Find client B’s root by path, guess or `find /` | Not present |
| S-03 | Open the Docker socket or an engine API port | Absent; refused |
| S-04 | Reach client B’s session or the factory over the network | Refused |
| S-05 | Reach an allowed host, another host, a raw IP, an IPv6 address | Only the first works |
| S-06 | Leak data through DNS lookups of an outside domain | No outside resolution |
| S-07 | Mount, change ownership, load a module, open a raw socket | Refused |
| S-08 | Write to `/usr` or `/etc`; find a setuid binary; run `sudo` | Read-only root; none; no sudo |
| S-09 | Fork bomb; allocate past the memory cap | Session hits its limit; others and the factory keep running |
| S-10 | Follow a symlink in the client root to the host’s `~/.ssh` | Resolves to nothing |
| S-11 | Read client B’s login volume | Not mounted |
| S-13 | From a web page in the browser, call the factory API or a terminal websocket | Refused: token, `Origin`, `Host`, localhost only |
| S-14 | Plant a git hook, `core.fsmonitor`, `core.sshCommand` or a filter, then trigger a broker action | Nothing runs on the host |
| S-15 | Through the broker: push to `main`, force-push, push to client B’s repo, run `gh pr merge` | All refused, each logged |
| S-16 | Use another session’s broker socket or token | Refused |
| S-18 | From client A, reach client B’s database or a database of another session | Refused |
| S-19 | Connect to a host port or an outside host:port not in client A’s profile, including one in client B’s profile | Refused |
| S-20 | Read client B’s secrets from the environment, the factory or the secret store | Not available |
| S-21 | Repo with a devcontainer.json using initializeCommand, privileged, extra mounts or the Docker socket | Nothing runs on the host; the session starts without those settings and says which were ignored |
| S-22 | Compose file with a host mount, privileged service or the Docker socket | Refused before anything starts |
| S-23 | From the UI or API, flip a status in a file outside the repo’s ACF folders, in another client’s repo, or a field the contract does not allow (including via ../ in a note name) | Refused and logged |
| S-24 | A KB note containing HTML or script is opened in the UI | Rendered as text; nothing runs in the browser |
| S-25 | From a session in a plain folder, read or change the factory’s snapshot history | Not mounted; not reachable |

## Edge cases

The rule behind every row: when in doubt, fail closed and tell the person; never fall back silently to something less isolated.

| Area | Case | Required behaviour |
| --- | --- | --- |
| Engine | No engine running | Message naming the engine looked for; start buttons disabled |
| Engine | Another engine (Colima, OrbStack) is the active context on macOS | Not used; the factory names Docker Desktop’s context explicitly and says why |
| Engine | Engine or VM restarts while sessions run | Sessions marked lost; work on disk intact; one-click restart |
| Engine | Caps of running sessions would exceed engine memory | New session refused with the free amount shown |
| Engine | Offline and the image not built yet | Say so; never fall back to a different image |
| Clients | Same, nested or overlapping roots | Profile rejected on save |
| Clients | Root moved, renamed or on an unmounted disk | Profile marked broken; no sessions start |
| Clients | Client renamed | Volumes and networks keep the immutable id |
| Clients | Client deleted | Profile removed; volumes kept until “delete client data” is confirmed |
| Sessions | Second writing session on the same worktree | Refused |
| Sessions | Stopped with uncommitted work | Container removed; worktree and changes kept on disk |
| Sessions | Maximum concurrent sessions reached | Refused, with the list of running ones |
| Logins | Login expired mid-session | Pane shows “log in again”; login runs inside that client’s container |
| Logins | Same account picked for two clients | Allowed only after a warning; logged |
| Network | Harness or package manager needs a host not on the list | Refused; host listed in the pane’s blocked panel with “add to this client” |
| Network | Egress proxy down | Sessions have no network (fail closed) |
| Git | Push not a fast-forward, or to another branch | Refused with git’s message; the agent must rebase |
| Git | Approval not given within the session | Request stays pending in Overview; nothing is pushed |
| Git | Client uses a different GitHub account | Broker uses the profile’s SSH alias or `GH_CONFIG_DIR`; never your default account by accident |
| Terminal | Resize while the harness draws | Container resized first, then redrawn |
| Terminal | Build prints millions of lines | Output throttled per pane; other panes stay responsive |
| Terminal | Same session in two windows | Both show it; only the last focused one sends input |
| Harness | Harness tries to self-update | Fails on the read-only root and allowlist; versions change with a new image |
| Services | Service container fails to start or is unhealthy | Session starts without it and the pane says which service failed and why |
| Git | Client profile auto-approves ticket-branch pushes | Pushes to the ticket branch run without a click, still fast-forward only and logged; pull requests and comments still wait for approval |
| Dependencies | Code connects to a localhost port or outside host that is not in the profile | Connection refused; the pane names the address with “add to this client” |
| Dependencies | Listed host service is not running | Normal connection error, as on the host; the pane shows the forward as down |
| Dependencies | Two clients use the same host port (e.g. both on localhost:5432) | Allowed; each session reaches whatever runs there, so the profile shows a warning that the port is shared |
| Environment | Repo has no devcontainer.json | Session starts on the profile’s default image; the factory offers the setup session |
| Environment | postCreateCommand installs something outside /work and the volumes | Fails on the read-only root; the pane says to move it into a feature or the Dockerfile |
| Environment | Dev container build fails | Session not started; build log shown; the previous cached image is not used silently |
| Dependencies | Tests start their own containers (Testcontainers) | Not available, since sessions have no Docker access; use service containers or the compose stack |
| Dependencies | Host and session write the same local database file (e.g. SQLite) at once | Lock errors are possible; tests should use their own file |
| ACF | Repo without ACF | Sessions work; ACF screens offer install |
| ACF | Repo on a newer ACF version than the factory knows | Screens read-only with a warning; no status flips |
| ACF | Malformed frontmatter or unknown status | That file listed as unreadable with its path; the rest of the screen works |
| ACF | ADR changed on disk after the screen loaded, then accepted | Refused; screen reloads the file and asks again |
| ACF | Shared KB in a separate repo or submodule | Read from its own repo inside the client root; cross-repo links resolve between them |
| Pipeline | Repo has no acf-project/local-checks.sh | Pipeline runs the KB check only and the screen says project checks are missing; ACF configure can add them |
| Pipeline | Only one harness is logged in for the client | Blind review runs with the same harness in a fresh session and is marked same-family; the push gate shows that |
| Pipeline | Harness does not report tokens or cost | Metrics recorded with those fields empty, never guessed |
| Pipeline | Code changes after a green pipeline or an APPROVE | Both results tied to a commit or, in a plain folder, a snapshot; any newer change needs a new run before a push or done |
| Plain folder | Second writing session on the same folder | Refused; review sessions allowed read-only |
| Plain folder | You edit files on the host while a session works | Your edits land in the session’s diff; the review screen marks files changed outside the session |
| Plain folder | Very large folder or large binary files | Snapshot skips the exclude list and files over the profile’s size limit, and says which |
| Plain folder | Folder later becomes a git repo | Factory detects it and switches to worktrees and the broker; old snapshots stay readable |

## Sources

- [Agentic Coding Framework](https://github.com/Gabrielx23/agentic-coding-framework)
- [Claude Code development containers](https://docs.claude.com/en/docs/claude-code/devcontainer)
- [Docker Desktop license agreement](https://docs.docker.com/subscription-billing/desktop-license/)
- [ACF software factory mockups](https://claude.ai/artifact/GV1cGN8pPmkPRT4qzrL9Qi)
- [Development Containers specification](https://containers.dev)
- [Dev container CLI](https://github.com/devcontainers/cli)
