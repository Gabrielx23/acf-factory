## T-03: Factory container layer (`claude`, `agy`, wrappers, forwarder, non-root)

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `runtime` (`[[runtime]]` in `acf-project/kb/language/runtime.md`)
- Repo: `acf-factory` (single-repo)
- Grounding spike: [SPIKE-01-harness-pinning.md](../spikes/SPIKE-01-harness-pinning.md)

### Guardrails
- Decision records: `[[ADR-001-session-containers]]`, `[[ADR-002-egress-proxy]]`, `[[ADR-005-git-broker]]`, `[[ADR-006-supported-platforms]]`, `[[ADR-007-phase1-harnesses]]`, `[[ADR-010-devcontainer-images]]`, `[[ADR-015-glibc-devcontainer-base-images]]`
- Domain terms: `Dev container file`, `Login volume`, `Harness`, `Session`
- Containers (C2): `[[c2-acf-factory]]` (`Ephemeral Session Container`, `Factory Backend`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Build the thin factory container layer on top of any Linux `arm64`/`amd64` `glibc` devcontainer base image (failing closed on `musl`/Alpine because upstream Antigravity CLI dropped Linux `musl` builds on 2026-12-22) with checksum-pinned `claude` and `agy` binaries, non-root user and login-volume mountpoint setup, read-only root compatibility, `git`/`gh` broker wrappers, and a localhost TCP forwarder. Provide deterministic layer build configuration and automated verification proving both harnesses and wrappers operate cleanly under hardened container flags.

### Definition of Done
- [ ] Factory layer build definition (`container/factory-layer/Dockerfile` plus supporting wrapper/forwarder/manifest assets) accepts an arbitrary `ARG BASE_IMAGE` and builds cleanly for `linux/arm64` and `linux/amd64` `glibc` base images, detecting `musl` (`[ -f /lib/libc.musl-x86_64.so.1 ] || [ -f /lib/libc.musl-aarch64.so.1 ] || ldd /bin/ls 2>&1 | grep -q musl`) and failing closed with an actionable message pointing to `glibc`-based devcontainers (upstream `antigravity.google/cli/install.sh` rejects musl and GCS musl tarballs return HTTP 404 as of 2026-12-22).
- [ ] Pinned native binaries from [SPIKE-01](../spikes/SPIKE-01-harness-pinning.md) are downloaded from immutable release URLs, verified by cryptographic digest (`sha256sum -c -` / `sha512sum -c -`) before install, and installed `0755 root:root` at `/usr/local/bin/claude` and `/usr/local/bin/agy` without requiring Node.js:
  - `claude` `2.1.352` (`https://downloads.claude.ai/claude-code-releases/2.1.352/<platform>/claude`):
    - `linux-arm64`: `c8cb45c2b0d99c8ff8c8d5c82bee3164a367da500de74635afb656278edf8588`
    - `linux-x64`: `8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa`
  - `agy` `1.6.1` (`https://storage.googleapis.com/antigravity-public/antigravity-cli/1.6.1-5833254750781440/<dir>/<tarball>`, extracting `antigravity`):
    - `linux-arm/cli_linux_arm64.tar.gz`: `285b61051acd1d6ff45caf837e7ec8c967fd19ebaae3f9f497f1e1518d90c7eed0cff59a5d210d59f52488655868e405f4fef4cd3d9c9908cd7288edf75cd474`
    - `linux-x64/cli_linux_x64.tar.gz`: `30b9f46b8d3574f6b264ea4599d98ef026e32b46e0bcb1605221d8e2796968adf7ab5e5fafefde73719bca5fc3cc481fdc2716061d0463c76961533e3ebcf2c0`
- [ ] Minimal base runtime dependencies are ensured when missing on the base image (`ca-certificates`, `bash`, `git`), without adding `sudo` or setuid binaries (`S-08`).
- [ ] Non-root user and read-only rootfs setup:
  - Preserves the base image's configured non-root `USER` (`UID:GID`, `$HOME`), or creates a dedicated non-root user (`agent`, `/home/agent`) when the base image defaults to `root` (`ADR-010`).
  - Pre-creates `$HOME/.claude`, `$HOME/.gemini`, and `/work` owned by the session `UID:GID` so empty named `Login volume`s are writable by the non-root user under `--read-only`.
  - Sets default update/telemetry suppression and config environment variables: `CLAUDE_CONFIG_DIR=<session-home>/.claude`, `DISABLE_UPDATES=1`, `DISABLE_AUTOUPDATER=1`, `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, `AGY_CLI_DISABLE_AUTO_UPDATE=true`.
  - Sets `WORKDIR /work` and final `USER` to the non-root user.
- [ ] Thin `git` and `gh` wrappers are installed `0755 root:root` ahead of system bins on `PATH` (e.g., `/usr/local/factory/bin`):
  - `git` wrapper forwards local subcommands (`status`, `diff`, `log`, `add`, `commit`, `branch`, `checkout`, `switch`, `rebase`, etc.) directly to the real `git` binary (avoiding recursive `PATH` lookup) and intercepts remote subcommands (`push`, `fetch`, `pull`, `clone`, `ls-remote`, including after global flags such as `-C`, `-c`, `--git-dir`, `--work-tree`, `--no-pager`) to route to the per-session git broker Unix socket (`ACF_GIT_BROKER_SOCK` + `ACF_GIT_BROKER_TOKEN`), failing closed with a clear error when unconfigured or unreachable.
  - `gh` wrapper routes every `gh` invocation to the broker socket and fails closed when unconfigured or unreachable (never invokes a direct `gh` binary).
- [ ] Static stdlib-Go localhost forwarder binary (`/usr/local/factory/bin/factory-forwarder`, `0755 root:root`, cross-compiled for `linux/$TARGETARCH`) listens on configured `127.0.0.1:<port>` specs and tunnels TCP via HTTP `CONNECT` to the configured egress proxy (`ACF_EGRESS_PROXY`), failing closed when unconfigured or proxy unreachable.
- [ ] `internal/runtime` exposes the pinned harness version/checksum catalog and deterministic layer cache-key helper (hashing base image/devcontainer digest + pinned harness versions + layer definition per `ADR-010`).
- [ ] Automated unit tests (`go test ./...`) and real-engine container verification tests pass on `debian:bookworm-slim` (and custom non-root UID) with `--read-only --cap-drop=ALL --security-opt=no-new-privileges --network=none --tmpfs /tmp:rw,noexec,nosuid,size=64m` and verify `alpine:3.20` (`musl`) fails closed; `sh acf/scripts/local-pipeline.sh` is green.
- [ ] `session-sync` checked KB and metrics.

### Constraints
- **Security-critical permission gate (`ACF_CHARTER.md`):** Both **Dockerfiles / container build definitions** and **Runtime code (`internal/runtime`)** are permission-gated. Do not start building or modifying these files until Gabriel explicitly approves `T-03` for build; record Gabriel as approver.
- Follow `acf/rules/coding.md` and `acf-project/CODING_STANDARDS.md` (deep modules, KISS, YAGNI, fail closed).
- Use Go standard library only (no third-party packages added to `go.mod`).
- **400-line budget & waiver:** Initially targeted <= 400 changed lines (with split option `T-03a`/`T-03b`). Gabriel explicitly waived the 400-LOC cap on 2026-12-22 to keep `T-03` as one cohesive `runtime` ticket including Dockerfile, multi-call `factory-helper`, runtime manifest, and full unit + hardened container security tests.
- Never embed host credentials, tokens, or SSH keys in the image or build context.
- Clean up all temporary test containers, images, and volumes created during container verification.

### Out of scope
- Bundled official devcontainer CLI invocation and `.devcontainer/devcontainer.json` sanitization (`S-21`, deferred to `T-23`).
- Creating per-client volumes or internal networks (`T-05`).
- Shared egress proxy implementation and live end-to-end TCP forwarding through the proxy (`T-06`, `T-21`).
- Ephemeral session container lifecycle (`T-07`) and interactive harness login flows (`T-11`).
- Host-side git broker daemon and approval queue (`T-14`, `T-15`).
- Native `linux/amd64` live container execution and Linux `rootless Podman` named-volume UID verification when building on macOS Apple Silicon (tracked as host-platform verification for Linux CI/host and the Phase 1 exit gate; all four `arm64`/`amd64` digests and platform branches are tested in `T-03`).

### Test plan
- **Unit tests (`go test ./...`, no container engine required):**
  - Pinned harness manifest completeness: all 4 glibc targets (`arm64`/`amd64` × `claude`/`agy`) present with valid 64-char SHA-256 (`claude`) and 128-char SHA-512 (`agy`) digests matching `Dockerfile`; `musl` spec rejected (`ErrUnsupportedLibc`); deterministic layer cache-key changes when base ref, harness version, or layer spec changes.
  - `git` wrapper routing tests (using a stub real `git` and a fake Unix socket): local commands (`status`, `commit`, `rev-parse`) reach real `git`; remote commands (`push`, `fetch`, `pull`, `clone`, `ls-remote`, plus `-C /work push` and `-c user.name=x fetch`) never reach real `git`, send request + token to `ACF_GIT_BROKER_SOCK`, and fail closed when socket/token is absent.
  - `gh` wrapper tests: every invocation routes to `ACF_GIT_BROKER_SOCK` and fails closed when unconfigured.
  - `factory-forwarder` tests (using an in-process mock HTTP `CONNECT` proxy): binds `127.0.0.1:<ephemeral>`, forwards TCP bytes bidirectionally through `CONNECT`, refuses non-loopback listen specs, and fails closed when proxy rejects or is down.
- **Container integration verification (opt-in under `-tags=security` or `ACF_RUN_SECURITY_TESTS=1` against local container engine):**
  - Verify `alpine:3.20` (`musl`) build fails closed with an error naming `glibc`.
  - Build factory layer over `debian:bookworm-slim` (`glibc`, default `agent` UID `1000`) and a custom non-root user case (`dev`, UID `1001`).
  - Run each built image with `--read-only --cap-drop=ALL --security-opt=no-new-privileges --network=none --tmpfs /tmp:rw,noexec,nosuid,size=64m` and temporary empty volumes at `$HOME/.claude`, `$HOME/.gemini`, `/work`:
    - `id -u` is non-zero; `touch /ro-check` fails with read-only root; no `sudo` installed (`! command -v sudo`).
    - `claude --version` outputs `2.1.352 (Claude Code)` (`rc=0`); `claude doctor` exits `0` with auto-updates disabled and working search; `claude update` is blocked (`DISABLE_UPDATES=1`).
    - `agy --version` outputs `1.6.1` (`rc=0`); `agy update` fails cleanly on read-only `/usr/local/bin`.
    - `git --version` and `git status` in `/work` succeed locally; `git push` and `gh pr view` fail closed via wrappers without invoking real remote git.
    - `factory-forwarder --help` (or version/usage check) runs cleanly as non-root.
- Run `sh acf/scripts/local-pipeline.sh` and confirm green exit.

### Owner
Gabriel (approved 2026-12-21)

### Definition of Ready check
- [x] Names one bounded context (`runtime`) and its language file (`acf-project/kb/language/runtime.md`).
- [x] Lists applicable decision records, domain terms, and C2 containers.
- [x] Goal is two sentences.
- [x] Every DoD item is verifiable by test or reviewer.
- [x] Includes Out of scope and Test plan.
- [x] Core SPIKE-01 risk is resolved; musl/Alpine fails closed in Phase 1 after upstream `agy` removed Linux musl builds (2026-12-22), while native `linux/amd64` execution and `rootless Podman` volume UID checks remain tracked for Linux/exit-gate verification and `agy` D-Bus OAuth belongs to `T-11`.
- [x] Approved by Gabriel (2026-12-21).
