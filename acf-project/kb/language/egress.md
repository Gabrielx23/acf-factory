---
id: lang-egress
type: language
context: egress
status: confirmed
approver: Gabriel
tags: [language, egress]
links: ["[[c1-acf-factory]]", "[[c2-acf-factory]]", "[[clients]]", "[[ADR-002-egress-proxy]]", "[[ADR-019-macos-git-broker-egress-tunnel]]"]
updated: 2026-12-27
---

# Egress ubiquitous language

## Context boundaries
- **Owns:** The shared egress proxy, per-client allowlist enforcement (hostname and port for HTTP(S) and plain TCP), proxy-side DNS resolution, and forwarding to allowlisted host or external project dependencies.
- **Must never:** Allow any host, IP, port, or outside DNS lookup not explicitly on the requesting client's `[[clients#Allowlist|Allowlist]]`.

## Egress proxy

- **Definition:** The single lightweight shared proxy that serves as the sole network exit for every client's internal-only container network, enforcing per-client `host:port` allowlists for HTTP(S) and plain TCP traffic and resolving DNS itself.
- **Rules and states:** Sessions sit on per-client internal networks with all network capabilities dropped (`NET_ADMIN` absent), so sessions cannot bypass or modify proxy rules. Raw IPs, IPv6 bypasses, unlisted hostnames, and external DNS exfiltration are refused (`S-05`, `S-06`, `S-19`). For host-running dependencies (e.g., Postgres on `localhost:5432`), a forwarder inside the session listens on the same `localhost` port and tunnels through the proxy to the host. If the proxy is down, sessions have no network (fail closed). Blocked attempts appear in the session pane with a one-click option to add the host to that client.
- **Not to be confused with:** The `[[git-broker#Git broker|Git broker]]` (GitHub remains forbidden on the egress allowlist; on Linux the broker uses a per-session Unix socket, while on macOS Docker Desktop its ephemeral loopback port is merged into `host_ports` solely for `CONNECT host.acf.internal:<port>` tunneling by `factory-helper` per `[[ADR-019-macos-git-broker-egress-tunnel]]`).
- **Prohibited synonyms:** NAT gateway, open proxy, host bridge.
- **Related:** `[[clients#Allowlist|Allowlist]]`, `[[c2-acf-factory]]`, `[[ADR-002-egress-proxy]]`, `[[ADR-019-macos-git-broker-egress-tunnel]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed
