# Security Policy

## Reporting a Vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Instead, report vulnerabilities privately through **GitHub Security Advisories** on this repository (Security tab → Report a vulnerability). Include:

- A clear description of the issue and potential impact
- Steps or a minimal proof of concept to reproduce it
- Your environment (OS, architecture, Docker Desktop version, `factory` commit/ref)

## Security Model & Boundaries

ACF Factory is designed to fail closed around these boundaries:

- **Loopback-only control plane:** The HTTP API and terminal WebSockets bind to `127.0.0.1` (or `::1`) and enforce a per-install auth token (`<data-dir>/auth.token`, mode `0600`) plus strict `Host` and `Origin` checks.
- **Container hardening:** Session containers run non-root with a read-only root filesystem, dropped Linux capabilities (`ALL`), `no-new-privileges`, and resource limits.
- **Network isolation:** Sessions attach only to internal per-client networks (`acf-net-<id>`) and route outbound traffic through the shared egress proxy with proxy-side DNS resolution and per-client `host:port` allowlists.
- **Credential isolation:** Host SSH keys, GitHub tokens, and the host Docker socket are never mounted into session containers. Remote `git`/`gh` commands go through the host-side Git broker.
- **Secret handling:** Optional client secrets are retrieved from the OS secret store at session start and never committed or logged.

Issues that bypass any of these boundaries (container escape, cross-client file/volume/network access, egress allowlist bypass, auth/Origin bypass, or secret/token leakage) are treated as high priority.
