# SPIKE-01: Linux Container Pinning for Claude Code (`claude`) and Antigravity CLI (`agy`)

- **Ticket:** `acf-project/blueprints/tickets/SPIKE-01-harness-pinning.md`
- **Bounded context:** `runtime` (`acf-project/kb/language/runtime.md`)
- **Architecture & ADRs:** `[[c2-acf-factory]]` (`Ephemeral Session Container`), `[[ADR-001-session-containers]]`, `[[ADR-006-supported-platforms]]`, `[[ADR-007-phase1-harnesses]]`, `[[ADR-010-devcontainer-images]]`
- **Verification date:** 2026-12-21
- **Local container engine used:** Docker Desktop 4.8.2 (Docker Engine `20.10.14`, `linux/arm64` on macOS Apple Silicon)

## Executive summary

Both Phase 1 harnesses (`claude` and `agy`) ship official standalone native Linux binaries for `arm64` and `amd64` in both `glibc` and `musl` variants. **Neither harness requires Node.js at runtime.** In `T-03`, the factory container layer should download pinned, checksum-verified native binaries directly into `/usr/local/bin/claude` and `/usr/local/bin/agy` (`0755`, owned by `root:root`) rather than invoking floating home-directory installers, select the `glibc` vs `musl` artifact from the devcontainer base image's libc, and set update/telemetry suppression environment variables.

Both harnesses were empirically verified inside throwaway hardened `linux/arm64` containers (`debian:bookworm-slim` and `alpine:3.20`) with `--read-only`, `--cap-drop=ALL`, `--security-opt=no-new-privileges`, `--user 1000:1000`, `--network=none`, `--tmpfs /tmp:rw,noexec,nosuid,size=64m`, and empty temporary volumes mounted at `CLAUDE_CONFIG_DIR=/home/agent/.claude`, `/home/agent/.gemini`, and `/work`. Both binaries executed `--version` cleanly and did not crash on startup when self-update or telemetry was blocked by read-only rootfs and absent network.

Six items remain **`unconfirmed`** and require live follow-up in `T-03`/`T-05`/`T-06`/`T-07`/`T-11` (detailed in Section 8): (1) native `linux/amd64` container execution (all four `amd64` artifact bytes and SHA-256/SHA-512 checksums were verified directly on the host, while live container execution ran only on `linux/arm64`), (2) Alpine/musl `claude doctor` / bundled `ripgrep` and execution without `libgcc`/`libstdc++`, (3) `agy` OAuth token persistence into `~/.gemini` when Linux Secret Service / D-Bus is absent, (4) default inference hostname for `agy` `modelProvider: "gemini"` (`GEMINI_API_KEY`), (5) `agy` telemetry outbound endpoint(s), and (6) interactive TUI/MCP execution under `/tmp:rw,noexec,nosuid,size=64m` plus `rootless Podman` named-volume UID mapping.

---

## 1. Official Linux `arm64`/`amd64` install methods & pinned versions

### Claude Code (`claude`)

- **Pinned version (`stable` channel on 2026-12-21):** `2.1.352` (commit `123a529f7471a9db5873bcac0e7d7b3e5e95eb5f`, buildDate `2026-12-17T02:54:36Z`; `latest` pointer was `2.1.353`).
- **Evidence sources:**
  - Official setup docs: `https://code.claude.com/docs/en/setup.md`
  - Official installer script: `https://claude.ai/install.sh`
  - Channel pointers: `https://downloads.claude.ai/claude-code-releases/stable` (`2.1.352`), `.../latest` (`2.1.353`)
  - Release manifest: `https://downloads.claude.ai/claude-code-releases/2.1.352/manifest.json`
  - Detached GPG signature & key (available from `2.1.89`+): `.../2.1.352/manifest.json.sig`, key `https://downloads.claude.ai/keys/claude-code.asc` (fingerprint `31DD DE24 DDFA B679 F42D 7BD2 BAA9 29FF 1A7E CACE`).
- **Recommended container install method (`T-03`):** Direct HTTPS download of the native binary from `downloads.claude.ai` + `sha256sum -c` verification + `install -m 0755 -o root -g root` to `/usr/local/bin/claude`.
  - Why not `curl https://claude.ai/install.sh | bash -s 2.1.352`? The script installs into `$HOME/.local/share/claude/versions/` and symlinks `$HOME/.local/bin/claude`, leaving the binary under `$HOME` and first downloading `latest` to bootstrap `claude install`.
  - Why not `npm install -g @anthropic-ai/claude-code@2.1.352`? Official docs confirm the npm package merely installs the same native binary via optional platform dependencies, while requiring Node.js 18+ at install time. (Signed `apt`/`dnf`/`apk` repos at `downloads.claude.ai/claude-code/{apt,rpm,apk}/stable` also exist, but vary by distro.)

| Target | Download URL | Size (bytes) | SHA-256 (`manifest.json`) | Verified |
| --- | --- | ---: | --- | --- |
| `linux-arm64` (glibc) | `https://downloads.claude.ai/claude-code-releases/2.1.352/linux-arm64/claude` | `343139912` | `c8cb45c2b0d99c8ff8c8d5c82bee3164a367da500de74635afb656278edf8588` | Downloaded, SHA-256 verified, executed |
| `linux-x64` (glibc) | `https://downloads.claude.ai/claude-code-releases/2.1.352/linux-x64/claude` | `319918768` | `8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa` | Downloaded & SHA-256 verified on host; container execution `unconfirmed` |
| `linux-arm64-musl` | `https://downloads.claude.ai/claude-code-releases/2.1.352/linux-arm64-musl/claude` | `334525464` | `25faf184d030daada8f53e358b7d54f6b1f57a2e0937d8d7f1423c9213caede4` | Downloaded, SHA-256 verified, executed |
| `linux-x64-musl` | `https://downloads.claude.ai/claude-code-releases/2.1.352/linux-x64-musl/claude` | `310547664` | `ab4bf3550a626975d2460a1f779ab86458cb953de7c54e7450af44dee4c5cfcb` | Downloaded & SHA-256 verified on host; container execution `unconfirmed` |

```sh
# Pinned glibc/musl install snippet for T-03 (run as root during image layer build)
curl -fsSL "https://downloads.claude.ai/claude-code-releases/${CLAUDE_VERSION}/${CLAUDE_PLATFORM}/claude" -o /tmp/claude
printf '%s  /tmp/claude\n' "${CLAUDE_SHA256}" | sha256sum -c -
install -m 0755 -o root -g root /tmp/claude /usr/local/bin/claude
rm -f /tmp/claude
```

### Antigravity CLI (`agy`)

- **Pinned version (on 2026-12-21):** `1.6.1` (immutable build ID `1.6.1-5833254750781440`).
- **Evidence sources:**
  - Official getting-started & install docs: `https://antigravity.google/docs/getting-started.md`, `https://antigravity.google/docs/install.md`
  - Official installer script: `https://antigravity.google/cli/install.sh`
  - Live platform release manifests: `https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/{linux_arm64,linux_amd64,linux_arm64_musl,linux_amd64_musl}.json`
  - Note: `https://antigravity.google/api/releases.json` listed `1.5.30` (2026-12-12) while the live updater manifests and host `agy --version` served `1.6.1`.
- **Recommended container install method (`T-03`):** Direct HTTPS download of the immutable versioned `.tar.gz` from `storage.googleapis.com/antigravity-public/antigravity-cli/<BUILD>/...` + `sha512sum -c` verification + extract single binary `antigravity` and `install -m 0755 -o root -g root` to `/usr/local/bin/agy`.
  - Why not `curl https://antigravity.google/cli/install.sh | bash`? `install.sh` accepts only `-d/--dir` and `-h/--help` (no version flag), always fetches the floating latest manifest, stages under `$HOME/.cache/antigravity/staging`, and invokes `agy install` to edit shell profiles.

| Target | Download URL (`storage.googleapis.com/antigravity-public/antigravity-cli/1.6.1-5833254750781440/...`) | Tarball size (bytes) | SHA-512 (manifest) | Verified |
| --- | --- | ---: | --- | --- |
| `linux_arm64` (glibc) | `.../linux-arm/cli_linux_arm64.tar.gz` | `120072918` | `285b61051acd1d6ff45caf837e7ec8c967fd19ebaae3f9f497f1e1518d90c7eed0cff59a5d210d59f52488655868e405f4fef4cd3d9c9908cd7288edf75cd474` | Downloaded, SHA-512 verified, executed |
| `linux_amd64` (glibc) | `.../linux-x64/cli_linux_x64.tar.gz` | `130971707` | `30b9f46b8d3574f6b264ea4599d98ef026e32b46e0bcb1605221d8e2796968adf7ab5e5fafefde73719bca5fc3cc481fdc2716061d0463c76961533e3ebcf2c0` | Downloaded & SHA-512 verified on host; container execution `unconfirmed` |
| `linux_arm64_musl` | `.../linux-arm-musl/cli_linux_arm64_musl.tar.gz` | `114915072` | `cb52ad3c4b7a4886b4b31c06b884843680d044aa182d27f45dc93a83e318f89adba92eb95f97747e4ec5e5b1f346fd96dd196a062ad6e297e5fc0ac9b6775134` | Downloaded, SHA-512 verified, executed |
| `linux_amd64_musl` | `.../linux-x64-musl/cli_linux_x64_musl.tar.gz` | `122875495` | `3083fa3981831e7d5e232e789fbf10fe8fe890448f223b8a2910991846904cc463760535d1f854649ea95e12996116b435c086dc9cff0b0af5241516ed03cd3a` | Downloaded & SHA-512 verified on host; container execution `unconfirmed` |

```sh
# Pinned glibc/musl install snippet for T-03 (run as root during image layer build)
curl -fsSL "${AGY_URL}" -o /tmp/agy.tar.gz
printf '%s  /tmp/agy.tar.gz\n' "${AGY_SHA512}" | sha512sum -c -
tar -xzf /tmp/agy.tar.gz -C /tmp antigravity
install -m 0755 -o root -g root /tmp/antigravity /usr/local/bin/agy
rm -f /tmp/agy.tar.gz /tmp/antigravity
```

---

## 2. Base runtime dependencies on arbitrary devcontainer images

| Dependency | `claude` (`2.1.352`) | `agy` (`1.6.1`) | Notes for `T-03` factory layer |
| --- | --- | --- | --- |
| **Node.js** | **Not required** | **Not required** | Verified in `debian:bookworm-slim` and `alpine:3.20` with no Node installed. |
| **C library (`glibc` vs `musl`)** | `glibc`: `libc.so.6`, `librt.so.1`, `libpthread.so.0`, `libdl.so.2`, `libm.so.6` (Debian 10+ / Ubuntu 20.04+). `musl`: `/lib/ld-musl-*.so.1` only in `ldd` (Alpine 3.19+). | `glibc`: `libc.so.6`, `libresolv.so.2`, `libpthread.so.0`, `libm.so.6`, `libdl.so.2`, `librt.so.1` (glibc >= 2.28 per Linux docs). `musl`: **statically linked** (`ldd`: `Not a valid dynamic program`). | Detect libc at build time using `[ -f /lib/libc.musl-x86_64.so.1 ] \|\| [ -f /lib/libc.musl-aarch64.so.1 ] \|\| ldd /bin/ls 2>&1 \| grep -q musl` (same check used by both official installers). On `debian:bookworm-slim` (glibc), `ldd` confirmed neither binary links `libstdc++`/`libgcc`. On `alpine:3.20`, the throwaway image included `libgcc` and `libstdc++` and only `--version` / `ldd` ran; running `claude` on Alpine without `libgcc`/`libstdc++` is `unconfirmed`. |
| **CA certificates** | Bundles Mozilla CAs + reads OS store (`CLAUDE_CODE_CERT_STORE=bundled,system`). | Uses OS CA store. | Ensure `ca-certificates` is installed in the factory layer (and update CA bundle if missing). |
| **Shell (`bash`/`zsh`)** | **Required** (`bash` or `zsh` needed for Bash tool; Alpine lacks `bash` by default). | Standard POSIX shell / `bash` recommended for tool commands. | Install `bash` on Alpine/minimal images if absent. |
| **`git` / `ripgrep`** | `ripgrep` verified bundled on glibc (`Search: OK (bundled)` in `claude doctor` on Debian). On Alpine/musl, bundled `ripgrep` was not tested (`unconfirmed`); per `code.claude.com/docs/en/troubleshooting.md#search-and-discovery-issues`, install `apk add ripgrep` and set `USE_BUILTIN_RIPGREP=0` if bundled search fails. `git` >= 2.31 optional for `claude`. | Optional for CLI binary; factory git workflows need `git`. | Install `git` if missing on base image (paired with `T-03`/`T-14` `git`/`gh` wrappers); verify `claude doctor` `Search:` line on Alpine in `T-03` (or install `ripgrep` + `USE_BUILTIN_RIPGREP=0`). |
| **Build-time tools** | `curl`/`wget`, `sha256sum` | `curl`/`wget`, `sha512sum`, `tar`, `gzip` | Either present during build stage or downloaded/verified on host by the Go factory backend and `COPY`'d into the thin layer (eliminates build-time tool requirements on minimal base images). |
| **Image size impact** | ~328 MB (`linux-arm64`) | ~332 MB extracted (`linux-arm64`) | Both binaries add ~660 MB uncompressed to the cached factory layer. |

---

## 3. Binary paths and version-check commands

| Harness | Container binary path | Ownership & mode | Version-check command | Verified output (`rc=0`) |
| --- | --- | --- | --- | --- |
| `claude` | `/usr/local/bin/claude` | `root:root`, `0755` | `claude --version` | `2.1.352 (Claude Code)` |
| `agy` | `/usr/local/bin/agy` | `root:root`, `0755` | `agy --version` | `1.6.1` |

Installing into `/usr/local/bin` (on default `PATH`) keeps binaries immutable on the read-only rootfs and avoids collision with `$HOME`. Note that `claude doctor` emits non-fatal informational warnings when `/usr/local/bin/claude` is used instead of `~/.local/bin/claude` (`Config install method: unknown`, `~/.local/bin/claude missing`), while exiting `0` and running normally.

---

## 4. Runtime writable paths under hardened container flags

Tested container posture (matching `[[ADR-001-session-containers]]`):
`--read-only --cap-drop=ALL --security-opt=no-new-privileges --user 1000:1000 --network=none --tmpfs /tmp:rw,noexec,nosuid,size=64m` with `$HOME=/home/agent` itself read-only (`touch /ro-check` and `touch /home/agent/ro-check` both failed with `Read-only file system`), and writable volumes mounted only at:

1. **`/work`** — single client root bind mount (working directory).
2. **`CLAUDE_CONFIG_DIR` (`/home/agent/.claude`)** — named `Login volume` for `claude`.
   - **Critical rule (`code.claude.com/docs/en/devcontainer.md`):** `CLAUDE_CONFIG_DIR` **must** be set to the exact mount path (`/home/agent/.claude`). Without `CLAUDE_CONFIG_DIR`, Claude Code attempts to write `~/.claude.json` directly into `$HOME`, which fails on a read-only `$HOME` and loses first-launch state.
   - **Verified paths written under `/home/agent/.claude`:** `.claude.json`, `backups/.claude.json.backup.*`, `debug/<session-id>.txt` (+ `latest` symlink), `plans/`, `plugins/store/`, `projects/<workspace-slug>/{memory/,*.jsonl}`, `sessions/`, `telemetry/` (only when telemetry is not disabled). Per `authentication.md`, Linux credentials are written to `$CLAUDE_CONFIG_DIR/.credentials.json` (`0600`) with no D-Bus/keyring requirement.
3. **`~/.gemini` (`/home/agent/.gemini`)** — named `Login volume` for `agy`.
   - **Verified paths written under `/home/agent/.gemini`:**
     - `antigravity-cli/{brain/<id>/{.system_generated,.user_uploaded,scratch},builtin/{.checksum,.manifest,contrib,plugins,skills},cache/{default_project_id.txt,last_conversations.json,onboarding.json},cli.log,conversation_summaries.db,conversations/<id>.db,crashes/,implicit/*.pb,installation_id,jetski_state.pbtxt,log/cli-*.log,media_cas/cas/,presence/<id>.lock,settings.json,updater/{update.lock,update_status.json}}`
     - `config/{.migrated,config.json,mcp_config.json,projects/default-cli-project.json}`
   - **Keyring caveat (`unconfirmed`):** Official docs (`antigravity.google/docs/install.md`, `cli/troubleshooting.md`) state `agy` stores OAuth tokens in the OS keyring (Linux Secret Service over D-Bus) and report `Error: failed to retrieve token: secret keyring is locked` when D-Bus/keyring is unavailable. Live OAuth completion without D-Bus was not tested here and must be verified in `T-11`. (`GEMINI_API_KEY` + `"modelProvider": "gemini"` in `~/.gemini/antigravity-cli/settings.json` bypassed keyring cleanly.)
4. **`/tmp` (`tmpfs`, small 64 MB)** — Both harnesses started cleanly with `rw,noexec,nosuid,size=64m` and left `/tmp` empty after version/startup/print-mode checks. (Note: project build tools or MCP servers inside a devcontainer may still require `exec` on `/tmp` or a larger size; harness startup itself did not.)

### Non-root UID, `$HOME`, and `Login volume` mountpoint ownership (`T-03` requirement)

Arbitrary devcontainer base images define different non-root users and `$HOME` paths (e.g., `vscode`, `node`, `dev`, or only `root`). When Docker mounts a brand-new empty named `Login volume` onto a target path that does not yet exist in the image (or is owned by `root:root`), Docker initializes the volume root as `root:root` (`0755`), causing `EACCES` for non-root sessions under `--read-only`. Therefore, the `T-03` factory layer must:

1. Resolve the base image's configured non-root user (`UID:GID`) and `$HOME` — or create a dedicated non-root user per `[[ADR-010-devcontainer-images]]` if the base image runs as `root`.
2. Pre-create the exact mountpoint directories (`$HOME/.claude` for `CLAUDE_CONFIG_DIR` and `$HOME/.gemini`) in the factory layer image owned by that session `UID:GID` (`0700` or `0755`) and set `HOME` and `CLAUDE_CONFIG_DIR` to match at runtime.
3. On Linux `rootless Podman` (`[[ADR-006-supported-platforms]]`), verify user-namespace UID mapping (`--userns=keep-id` or volume `chown` semantics) during `T-03`/`T-05` so non-root container UIDs can write to named `Login volume`s (`unconfirmed` on this macOS Docker Desktop host).

---

## 5. Self-update and telemetry behavior under read-only root + allowlist

### Recommended container environment variables (`T-03`)

```ini
# Claude Code
CLAUDE_CONFIG_DIR=/home/agent/.claude
DISABLE_UPDATES=1
DISABLE_AUTOUPDATER=1
CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1

# Antigravity CLI
AGY_CLI_DISABLE_AUTO_UPDATE=true
```

- **Why `DISABLE_UPDATES=1` for `claude`:** Per `code.claude.com/docs/en/env-vars.md`, `DISABLE_AUTOUPDATER=1` only stops background checks, whereas `DISABLE_UPDATES=1` also blocks manual `claude update` and `claude install`.
- **`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` caveat:** Disables telemetry, error reporting, `/feedback`, release-notes fetch, and feature-flag fetching (note: any non-empty value including `0` or `false` keeps it active; unset to re-enable). Does not disable the WebFetch preflight check (`skipWebFetchPreflight: true` in settings) or official marketplace auto-install (`CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1`).
- **`agy` telemetry:** Per `antigravity.google/docs/cli/reference.md`, `Enable Telemetry` in `/config` is stored with the account rather than in `settings.json`, and no official `AGY_*` env var to disable telemetry is documented.

### Empirically verified behavior under `--read-only` + `--network=none`

- **`claude` (hardened env):** `claude --version` -> `rc=0`; `claude doctor` -> `Auto-updates: disabled (set by env: DISABLE_UPDATES)`, `API connectivity: Not tested: CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC is set`, `rc=0`; `claude update` -> `Updates are disabled by your administrator.`, `rc=0`.
- **`claude` (all disable env vars unset):** `claude --version` -> `rc=0`; `claude -p "hi"` -> clean `Not logged in · Please run /login` (`rc=1`, no crash; failed telemetry events queued in `$CLAUDE_CONFIG_DIR/telemetry/1p_failed_events.*.json`); manual `claude update` failed cleanly (`EAI_AGAIN downloads.claude.ai`, `rc=1`).
- **`agy` (with and without `AGY_CLI_DISABLE_AUTO_UPDATE=true`):** `agy --version` -> `1.6.1` (`rc=0`); `agy --no-server -p "ping"` and default-server `agy -p "ping"` initialized `~/.gemini/antigravity-cli/` cleanly without crashing on read-only `/usr/local/bin` or blocked network (exited cleanly on auth/print timeout); explicit `agy update` failed cleanly with `Error: directory /usr/local/bin is not fully accessible (readable: true, writable: false)` (`rc=1`).

---

## 6. Outbound `host:port` endpoints for default client allowlists (`T-04`/`T-06`)

All endpoints use **TCP port 443** (HTTPS). Both harnesses respect `HTTPS_PROXY`/`HTTP_PROXY`/`NO_PROXY` (`claude` does not support SOCKS proxies; `code.claude.com/docs/en/network-config.md`).

### Claude Code (`claude`)
Source: `https://code.claude.com/docs/en/network-config.md#network-access-requirements`

| Category | `host:port` | Purpose |
| --- | --- | --- |
| **Required (container default allowlist)** | `api.anthropic.com:443` | Model API (`/v1/messages*`), WebFetch safety check, feature flags |
| **Required (container default allowlist)** | `claude.ai:443` | `claude.ai` account sign-in |
| **Required (container default allowlist)** | `claude.com:443` | Sign-in redirect; docs WebFetch |
| **Required (container default allowlist)** | `platform.claude.com:443` | Console auth + OAuth token exchange, refresh, and revocation (required for both `claude.ai` and Console) |
| **Optional (enterprise SSO / host browser login)** | `sso.claude.com:443` | Organization SSO sign-in flow |
| **Host-browser sign-in only (not needed in container)** | `hcaptcha.com:443`, `*.hcaptcha.com:443`, `challenges.cloudflare.com:443` | Browser bot/challenge checks during interactive sign-in on host browser |
| **Optional (opt-in features)** | `mcp-proxy.anthropic.com:443` (claude.ai MCP; disable with `ENABLE_CLAUDEAI_MCP_SERVERS=false`), `code.claude.com:443` (docs), `*.frame.claudeusercontent.com:443` (artifacts; disable with `CLAUDE_CODE_DISABLE_ARTIFACT=1`) | Only if client enables those features |
| **Keep blocked in session allowlists** | `downloads.claude.ai:443`, `storage.googleapis.com:443`, `http-intake.logs.us5.datadoghq.com:443`, `browser-intake-us5-datadoghq.com:443` | Native auto-updater / binary downloads and optional Datadog telemetry/error intake |

### Antigravity CLI (`agy`)
Source: `https://antigravity.google/docs/business/networking.md#network-allowlists-and-mtls-endpoints` + live OAuth URL captured in throwaway container (`https://accounts.google.com/o/oauth2/auth?...&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback`).

| Category | `host:port` | Purpose |
| --- | --- | --- |
| **Required (OAuth sign-in & core client services)** | `accounts.google.com:443`, `oauth2.googleapis.com:443`, `antigravity.google:443`, `www.googleapis.com:443`, `cloudcode-pa.googleapis.com:443` | Google OAuth login, token refresh, callback, user profile, client config & project/license discovery |
| **Required for Personal / Gemini Team / Workspace PAYG** | `daily-cloudcode-pa.googleapis.com:443`, `aicode.googleapis.com:443` | Consumer, Team, and Workspace PAYG inference & orchestration (note: blocking these blocks Team and Workspace PAYG as well as personal accounts) |
| **Required for Gemini Enterprise / GCP project (Global)** | `businessaicode.googleapis.com:443`, `aiplatform.googleapis.com:443`, `cloudresourcemanager.googleapis.com:443`, `discoveryengine.googleapis.com:443` | Enterprise AI orchestration, Gemini Platform API, GCP project discovery, Discovery Engine |
| **Optional (Regional US/EU Enterprise or BYOID/WIF SSO)** | `businessaicode.{us,eu}.rep.googleapis.com:443`, `aiplatform.{us,eu}.rep.googleapis.com:443`, `*-aiplatform.googleapis.com:443`, `{us,eu}-discoveryengine.googleapis.com:443`, `auth.cloud.google:443`, `sts.googleapis.com:443` | Only when client uses `us`/`eu` residency or enterprise WIF/BYOID SSO (mTLS variants `*.mtls.googleapis.com:443` if mTLS is used) |
| **Direct `GEMINI_API_KEY` (`modelProvider: "gemini"`)** | `unconfirmed` (overridable via `GOOGLE_GEMINI_BASE_URL`) | Official CLI docs (`install.md`, `business/networking.md`) do not explicitly print the default Gemini Developer API hostname |
| **Telemetry intake (`Enable Telemetry` in `/config`)** | `unconfirmed` | Official CLI docs (`cli/reference.md`, `business/networking.md`) do not list dedicated telemetry ingest hostnames; keep unlisted hosts blocked by default and inspect proxy deny logs during `T-06`/`T-11` |
| **Keep blocked in session allowlists** | `antigravity-cli-auto-updater-974169037036.us-central1.run.app:443`, `antigravity-hub-auto-updater-974169037036.us-central1.run.app:443`, `storage.googleapis.com:443` | CLI/App auto-updater manifests and GCS release downloads (`/antigravity-public/`) |

---

## 7. Captured live container verification output

### Throwaway hardened `debian:bookworm-slim` (`linux/arm64`)

Command posture: `docker run --rm --platform linux/arm64 --read-only --cap-drop=ALL --security-opt=no-new-privileges --user 1000:1000 --network=none --tmpfs /tmp:rw,noexec,nosuid,size=64m -v spike01-claude:/home/agent/.claude -v spike01-agy:/home/agent/.gemini -v spike01-work:/work spike01-glibc:arm64 ...`

```text
=== ENV & IDENTITY ===
uid=1000(agent) gid=1000(agent) groups=1000(agent)
Linux 88803bbec123 5.10.104-linuxkit #1 SMP PREEMPT Thu Mar 17 17:05:54 UTC 2022 aarch64 GNU/Linux
/usr/local/bin/claude
/usr/local/bin/agy
-rwxr-xr-x 1 root root 332M Dec 21 12:16 /usr/local/bin/agy
-rwxr-xr-x 1 root root 328M Dec 21 12:15 /usr/local/bin/claude
=== RO ROOTFS CHECK ===
touch: cannot touch '/ro-check': Read-only file system
touch: cannot touch '/home/agent/ro-check': Read-only file system
=== VERSION CHECKS (env hardened) ===
2.1.352 (Claude Code)
claude --version rc=0
1.6.1
agy --version rc=0
=== CLAUDE CHECKS (env hardened) ===
Not logged in. Run claude auth login to authenticate.
claude auth status rc=1
Updates are disabled by your administrator. Contact your IT team to get the latest version.
claude update (DISABLE_UPDATES=1) rc=0
Not logged in · Please run /login
claude -p (hardened, no net) rc=1
=== CLAUDE DOCTOR ===
Running: native (2.1.352) | Platform: linux-arm64 | Path: /usr/local/bin/claude
Search: OK (bundled) | Auto-updates: disabled (set by env: DISABLE_UPDATES)
API connectivity: Not tested: CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC is set
claude doctor rc=0
=== AGY CHECKS (env hardened & unset) ===
Error: not signed in; run 'agy login' to sign in (agy login --status rc=1)
Error: directory /usr/local/bin is not fully accessible (readable: true, writable: false) (agy update rc=1)
```

### Throwaway hardened `alpine:3.20` (`linux/arm64`, musl)

Command posture: `docker run --rm --platform linux/arm64 --read-only --cap-drop=ALL --security-opt=no-new-privileges --user 1000:1000 --network=none --tmpfs /tmp:rw,noexec,nosuid,size=64m -v spike01-claude:/home/agent/.claude -v spike01-agy:/home/agent/.gemini -v spike01-work:/work spike01-musl:arm64 /bin/bash -c '...'`

```text
uid=1000(agent) gid=1000(agent)
Linux 8ac3b43b78b7 5.10.104-linuxkit #1 SMP PREEMPT Thu Mar 17 17:05:54 UTC 2022 aarch64 Linux
	/lib/ld-musl-aarch64.so.1 (0xffff9b7e3000)
	libc.musl-aarch64.so.1 => /lib/ld-musl-aarch64.so.1 (0xffff9b7e3000)
---
/lib/ld-musl-aarch64.so.1: /usr/local/bin/agy: Not a valid dynamic program
---
2.1.352 (Claude Code)
rc=0
1.6.1
rc=0
Error: not signed in; run 'agy login' to sign in
rc=1
```

### Host-side `linux/amd64` artifact checksum verification

Direct streaming download + hash check (`curl -fsSL <url> | shasum -a 256` / `shasum -a 512`) matched all four `amd64` manifest hashes byte-for-byte:

```text
8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa  -  # claude 2.1.352 linux-x64
ab4bf3550a626975d2460a1f779ab86458cb953de7c54e7450af44dee4c5cfcb  -  # claude 2.1.352 linux-x64-musl
30b9f46b8d3574f6b264ea4599d98ef026e32b46e0bcb1605221d8e2796968adf7ab5e5fafefde73719bca5fc3cc481fdc2716061d0463c76961533e3ebcf2c0  -  # agy 1.6.1 linux-x64
3083fa3981831e7d5e232e789fbf10fe8fe890448f223b8a2910991846904cc463760535d1f854649ea95e12996116b435c086dc9cff0b0af5241516ed03cd3a  -  # agy 1.6.1 linux-x64-musl
```

All throwaway images (`spike01-glibc:arm64`, `spike01-musl:arm64`) and temporary volumes (`spike01-claude`, `spike01-agy`, `spike01-work`) were removed after verification (`docker ps -a`, `docker images`, and `docker volume ls` confirmed zero `spike01` artifacts remaining).

---

## 8. Unconfirmed items & handoff notes for `T-03` / `T-04` / `T-05` / `T-11`

| # | Item | Status | Reason & follow-up |
| --- | --- | --- | --- |
| 1 | Live execution of `linux-x64` / `linux-x64-musl` binaries in hardened `linux/amd64` container | `unconfirmed` | Local host is Apple Silicon (`linux/arm64`). All four `amd64` artifact downloads matched their exact 64-char SHA-256 / 128-char SHA-512 manifest digests byte-for-byte via host streaming verification (an earlier emulated `amd64` Docker build failed `sha256sum -c -` due to a 63-char transcription typo in the throwaway Dockerfile and was not retried to avoid heavy emulated builds). Verify native `linux/amd64` container execution in `T-03` / Phase 1 exit gate. |
| 2 | Alpine/musl `claude doctor` (bundled `ripgrep`) and execution without `libgcc`/`libstdc++` | `unconfirmed` | `alpine:3.20` throwaway image had `libgcc` and `libstdc++` installed and ran only `--version` / `ldd` (not `claude doctor` or Search). Per `code.claude.com/docs/en/troubleshooting.md#search-and-discovery-issues`, verify `claude doctor` on minimal Alpine in `T-03` and install `ripgrep` + set `USE_BUILTIN_RIPGREP=0` (and keep `libgcc`/`libstdc++` if required). |
| 3 | `agy` OAuth credential persistence inside `~/.gemini` without Linux D-Bus / Secret Service | `unconfirmed` | Official docs state `agy` stores OAuth tokens in Linux Secret Service via D-Bus. Live OAuth sign-in was not executed in the offline throwaway container. Verify `agy login --no-browser` inside a D-Bus-free session container in `T-11`; if D-Bus is required, evaluate `file`-backed keyring or headless D-Bus vs `GEMINI_API_KEY` / ADC (and update `ADR-007` / `runtime.md` if needed). |
| 4 | Default inference hostname for `agy` `modelProvider: "gemini"` (`GEMINI_API_KEY`) | `unconfirmed` | Not printed in official Antigravity CLI docs (`install.md` / `business/networking.md`); confirm via proxy logs during `T-06`/`T-11` if API-key mode is added to default allowlists. |
| 5 | `agy` telemetry outbound host(s) | `unconfirmed` | `cli/reference.md` notes an account-stored `Enable Telemetry` toggle with no disable env var, and `business/networking.md` does not list separate telemetry ingest hostnames; keep unlisted hosts blocked by default and observe egress proxy logs in `T-06`/`T-11`. |
| 6 | Interactive TUI/MCP execution under `/tmp:rw,noexec,nosuid,size=64m` and `rootless Podman` volume UID mapping | `unconfirmed` | Only non-interactive `--version`, `claude doctor`, `agy login --status`, and print-mode startup were tested on macOS Docker Desktop. Verify interactive sessions, devcontainer build tools, and Linux `rootless Podman` (`ADR-006`) named-volume UID mapping in `T-03`/`T-05`/`T-07`. |

---

## 9. Session sync, permission-gated changes, and metrics

- **Session sync (`acf/skills/session-sync.md`):** Nothing in `acf-project/kb/` changed (`acf-project/kb/raw/` has no un-ingested files; no domain terms, C1/C2 views, or ADRs were modified). Flagged item #3 (`agy` D-Bus/keyring OAuth persistence) for `T-11` verification.
- **Permission-gated changes:** Updated report path in `acf-project/blueprints/tickets/SPIKE-01-harness-pinning.md` and placed this report at `acf-project/blueprints/spikes/SPIKE-01-harness-pinning.md` (explicitly approved by Gabriel, 2026-12-21).
- **Local metrics:** To be recorded in `acf-project/metrics.md` via `sh acf/scripts/collect-metrics.sh --local` (approved by Gabriel, 2026-12-21) once blind review returns `APPROVE`.

<!-- acf-metrics
ticket: SPIKE-01
job_type: build-from-spec
model: Gemini 4 Neon (High)
review_model: Gemini 4 Neon (High) (same-family, fresh session)
tokens_used: unmetered
cost_usd: unmetered
budget_usd: unmetered
rework_cycles: 2
first_pass_approved: false
-->
