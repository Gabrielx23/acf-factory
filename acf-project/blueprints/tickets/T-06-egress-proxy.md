## T-06: Shared egress proxy with per-client allowlists and proxy-side DNS

### Context
- Blueprint: [bp-1-phase1.md](../bp-1-phase1.md)
- Bounded context: `egress` (`[[egress]]` in `acf-project/kb/language/egress.md`)
- Repo: `acf-factory` (single-repo)
- Grounding references: `internal/clients/clients.go`, `cmd/factory-helper/main.go` (`parseProxyAddr`), [SPIKE-01-harness-pinning.md](../spikes/SPIKE-01-harness-pinning.md) Section 6, `[[c2-acf-factory]]`

### Guardrails
- Decision records: `[[ADR-002-egress-proxy]]`, `[[ADR-004-go-backend-sqlite]]`, `[[ADR-005-git-broker]]`
- Domain terms: `Egress proxy`, `Allowlist`, `Client`, `Client profile`
- Containers (C2): `[[c2-acf-factory]]` (`Shared Egress Proxy`, `Factory Backend`, `Ephemeral Session Container`)

### Budget
- Max tokens: unmetered
- Max cost (USD): unmetered

### Goal
Implement the shared HTTP(S) egress proxy in `internal/egress` and its lightweight containerised binary `cmd/factory-egress` (`container/egress-proxy/Dockerfile`) enforcing per-client `host:port` allowlists and proxy-side DNS resolution across one dedicated listener per client. Fail closed on unlisted hosts, mismatched ports, raw IPv4/IPv6 addresses, IPv6 escapes, GitHub hosts, private/loopback DNS rebinding, malformed/hand-edited allowlists, and outside DNS queries (`S-05`, `S-06`).

### Definition of Done
- [x] `internal/egress` implements fail-closed allowlist validation and policy compilation (re-validating loaded or hand-edited client allowlists before applying rules, never trusting pre-saved JSON blindly):
  - Rejects empty allowlists, surrounding whitespace or control characters, missing or non-canonical/out-of-range ports (`1`–`65535`), wildcard hostnames, single-label/`localhost` names, raw IPv4 and IPv6 literals, non-canonical IPv4 forms (`127.1`, `0177.0.0.1`, `0x7f.0.0.1`, integer IPs), and GitHub hosts (`github.com`, `*.github.com` per `clients.md`/`ADR-005`).
  - Preserves the previous valid policy (or refuses client listener activation) if a reloaded allowlist fails validation.
  - Supports the required harness defaults from [SPIKE-01](../spikes/SPIKE-01-harness-pinning.md) Section 6 (`claude`/`agy` over TCP `443`) while keeping updater and telemetry hosts blocked unless explicitly allowlisted.
- [x] `internal/egress` implements the shared multi-client HTTP(S) proxy with **one dedicated listener per client** (attributing every request strictly by bound listener, requiring no `Proxy-Authorization` userinfo in proxy URLs to match `cmd/factory-helper`'s `parseProxyAddr`):
  - Handles HTTPS `CONNECT host:port` tunnels and absolute-URI HTTP requests (`http://host:port/...`) strictly when the normalized `host:port` matches that client's compiled allowlist; refuses relative-URI requests, mismatched `Host` vs URI authority, userinfo in authority, unlisted hosts, and unlisted ports with `403 Forbidden`.
  - Performs **all DNS resolution proxy-side** via an injectable resolver (`net.Resolver` by default) only *after* allowlist approval (preventing DNS exfiltration for denied domains) and dials the resolved IP directly (preventing DNS-rebinding TOCTOU).
  - Enforces an anti-SSRF / IPv6-escape dial guard on resolved IPs: refuses loopback (`127.0.0.0/8`, `::1`), link-local (`169.254.0.0/16`, `fe80::/10`), RFC1918 private (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`), CGNAT (`100.64.0.0/10`), unspecified (`0.0.0.0`, `::`), multicast, and IPv6 ULA (`fc00::/7`) addresses by default, and blocks IPv6 egress unless explicitly allowed (`S-05`, `S-06`).
  - Strips hop-by-hop proxy headers (`Proxy-Connection`, `Proxy-Authorization`, etc.), applies bounded connect/header timeouts, and supports dynamic add/update/remove of client policies/listeners and graceful shutdown.
- [x] Blocked-attempt recording: captures structured blocked events (`Timestamp`, `ClientID`, `Target` `host:port`, `Reason`) in a bounded ring buffer and optional callback so session panes can surface blocked hosts with "add to this client" (`egress.md`, `ADR-002`), while **never logging auth headers, query strings, bodies, or credentials** (`S-20`).
- [x] Proxy URL / env formatting helper emits `ACF_EGRESS_PROXY`, `HTTP_PROXY`, and `HTTPS_PROXY` **without a trailing slash** (`http://host:port` or `host:port`) and sets `NO_PROXY=127.0.0.1,localhost`, validated for compatibility with `cmd/factory-helper/main.go`'s `parseProxyAddr` and `claude`/`agy` (`SPIKE-01` Section 6).
- [x] Lightweight containerised proxy entrypoint (`cmd/factory-egress` + `container/egress-proxy/Dockerfile`, static stdlib Go binary, non-root user, read-only-root compatible) exposes an internal control endpoint (Unix socket) to configure/update/remove client listeners and allowlists and query blocked events, staying well within the 250 MB factory+proxy memory budget (`ADR-002`, `ADR-004`).
- [x] Real-engine security tests (`tests/security/egress_test.go`, `//go:build security`) verify **`S-05`** and **`S-06`** from throwaway hardened containers attached solely to `T-05`'s `Internal: true` networks (`acf-net-<id>`):
  - `S-05`: Allowlisted host through Client A's proxy listener succeeds; unlisted host, unlisted port on an allowlisted host, Client B's allowlisted host, raw IPv4, and raw IPv6 are all refused.
  - `S-06`: Direct outside DNS lookup from inside Client A's container fails with no external resolution, and blocked proxy requests trigger zero upstream DNS queries.
  - Fail-closed when proxy is down: stopping the egress proxy container leaves Client A's container with zero outbound network connectivity.
- [x] `go vet ./...`, `go test ./...`, and `sh acf/scripts/local-pipeline.sh` pass cleanly (and `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh` passes against the local container engine).
- [x] `session-sync` checked KB and metrics.

### Constraints
- **Security-critical permission gate (`ACF_CHARTER.md`):** Egress proxy code (`internal/egress`, `cmd/factory-egress`), Dockerfiles (`container/egress-proxy/Dockerfile`), and security tests (`tests/security/`) are permission-gated. Do not start building until Gabriel explicitly approves `T-06` for build; record Gabriel as approver.
- **Bounded context purity (`egress.md`, `CODING_STANDARDS.md`):** `internal/egress` and `cmd/factory-egress` must never import `internal/runtime` or call the Docker Engine API (only `runtime` talks to the Docker Engine API).
- Follow `acf/rules/coding.md` and `acf-project/CODING_STANDARDS.md` (deep modules, LoB, KISS, YAGNI, fail closed).
- Use Go standard library only (`go.mod` unchanged).
- Stay under 400 changed lines (or pause and ask Gabriel for an explicit waiver/split if proxy core + control server + Dockerfile + security tests exceed 400 LOC).
- **Rootless Podman risk note (`bp-1-phase1.md` Risk list):** Verify `S-05`/`S-06` live on Docker Desktop during `T-06`; Linux `rootless Podman` integration verification of egress proxy DNS and container internal-network connectivity remains tracked for Linux host verification / Phase 1 exit gate (and plain-TCP host forwarding in `T-21`).

### Out of scope
- Plain TCP forwarding for host-running services (`localhost:5432`) and outside TCP dependencies (`T-21`, `S-19`).
- Wiring shared egress proxy container startup/network-attachment into `factory serve` and ephemeral session lifecycle (`T-07`).
- Session-pane blocked-hosts UI and one-click "add to this client" flow (`T-18`, `T-33`).
- SQLite audit log persistence (`T-16`).
- Live `agy` `GEMINI_API_KEY` / telemetry endpoint discovery during interactive login (`T-11`).
- Live Linux rootless Podman verification when building on macOS Apple Silicon (tracked on Linux / Phase 1 exit gate).

### Test plan
- **Unit tests (`internal/egress/...`, no container engine required, using local mock HTTP/TLS upstreams and an injectable DNS resolver):**
  - **Fail-closed allowlist re-validation:** Reject empty allowlist, missing port, invalid ports (`0`, `65536`, `0443`), whitespace/CRLF, wildcards (`*.example.com:443`), raw IPv4 (`1.2.3.4:443`), non-canonical IPv4 (`127.1:443`, `0177.0.0.1:443`, `0x7f.0.0.1:443`), raw IPv6 (`[::1]:443`, `[2606:2800:220:1:248:1893:25c8:1946]:443`), `localhost:443`, `github.com:443`, `api.github.com:443`, `uploads.github.com:443`; verify failed policy reload retains the prior valid policy.
  - **Per-client isolation & enforcement:** Configure Client A (`allowed-a.test:443`) and Client B (`allowed-b.test:443`) on separate listeners. Verify `CONNECT` and absolute-URI HTTP succeed only for each client's own allowlisted `host:port`, and return `403` for the sibling client's host, unlisted host, wrong port (`allowed-a.test:80`), raw IPv4/IPv6, mismatched `Host` header, relative URI, and authority userinfo.
  - **Proxy-side DNS & anti-SSRF guard:** Confirm resolver is never called for denied hosts (zero DNS exfiltration via proxy) and dialing fails closed when DNS resolves to `127.0.0.1`, `10.0.0.1`, `172.16.0.1`, `192.168.1.1`, `169.254.169.254`, `100.64.0.1`, `::1`, `fc00::1`, or `fe80::1`.
  - **Proxy URL formatting (carry-forward):** Verify `ACF_EGRESS_PROXY`, `HTTP_PROXY`, and `HTTPS_PROXY` contain no trailing slash (`http://host:port` or `host:port`), no userinfo, and pass `cmd/factory-helper`'s proxy-URL validation constraints.
  - **Blocked-event recording & secret hygiene:** Confirm blocked requests record `(ClientID, Target, Reason)` in the bounded buffer and invoke observer callbacks without leaking `Authorization`, `Proxy-Authorization`, query strings, or bodies.
  - **Control endpoint & lifecycle:** Add/update/remove client listeners dynamically over Unix socket, handle concurrent tunnels, and shut down cleanly without leaking goroutines or sockets.
- **Real-engine security tests (`tests/security/egress_test.go`, `//go:build security`, `S-05` & `S-06`):**
  - Build `container/egress-proxy/Dockerfile`, provision two clients (`t06-a`, `t06-b`) internal-only networks via `T-05` (`EnsureClientResources`), run the shared egress proxy container attached to an outbound bridge + both internal networks, and run throwaway hardened containers on `acf-net-t06-a`:
    - `S-05`: Allowlisted host via Client A's proxy listener succeeds; unlisted host, unlisted port, Client B's allowlisted host, raw IPv4, and raw IPv6 all fail.
    - `S-06`: Direct outside DNS lookup from inside the container on `acf-net-t06-a` returns no external resolution, and denied proxy requests perform zero upstream DNS lookups.
    - Proxy-down fail-closed check: stopping the proxy container cuts all outbound connectivity from Client A's container.
  - Clean up all containers, images, volumes, and networks in `t.Cleanup`.
- Run `sh acf/scripts/local-pipeline.sh` (and `ACF_RUN_SECURITY_TESTS=1 sh acf/scripts/local-pipeline.sh` against the local engine).

### Owner
Gabriel (approved 2026-12-22)

### Definition of Ready check
- [x] Names one bounded context (`egress`) and its language file (`acf-project/kb/language/egress.md`).
- [x] Lists applicable decision records, domain terms, and C2 containers.
- [x] Goal has two sentences.
- [x] Every DoD item is verifiable by test or reviewer.
- [x] Includes Out of scope and Test plan.
- [x] BP-1 rootless Podman egress risk is explicitly scoped (Docker Desktop verified live in `T-06`; Linux rootless Podman verification tracked on Linux / Phase 1 exit gate and `T-21`); `T-05` is readied as predecessor.
- [x] Approved by Gabriel (2026-12-22).
