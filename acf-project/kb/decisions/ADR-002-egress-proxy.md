---
id: ADR-002
type: decision
context: egress
status: Accepted
approver: Gabriel
tags: [adr, egress, security]
links: ["[[egress]]", "[[clients]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-002: Shared egress proxy with per-client allowlists

## Context
A session needs to reach its harness API, stack package registries, and declared project dependencies (host or external databases/queues), while being prevented from exfiltrating client code or secrets to arbitrary internet hosts, raw IPs, the host LAN, or other sessions (including via DNS tunneling).
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Place each client's sessions on a per-client internal-only container network whose sole exit is one lightweight shared egress proxy. The proxy enforces each client's `host:port` allowlist for HTTP(S) and plain TCP traffic and performs all DNS resolution itself. Sessions run with no network capabilities (`NET_ADMIN` dropped) so agents cannot alter network rules. Host dependencies listed in the profile are reached through a localhost forwarder inside the session tunnelling through the proxy. If the proxy is down, sessions fail closed with no network.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Direct internet access or host networking from containers: allows arbitrary data exfiltration and LAN/cross-session access.
- Per-container iptables firewall managed inside the container: requires `NET_ADMIN` capability, allowing a compromised agent to bypass rules.
- One proxy container per client: unnecessary memory overhead against the 250 MB factory + proxy target.

## Consequences
- Arbitrary outbound hosts, raw IPs, IPv6 bypasses, unlisted ports, and external DNS lookups are refused (`S-04`, `S-05`, `S-06`, `S-19`).
- When a tool needs a new host, the session fails closed and surfaces the blocked host in the pane with a one-click "add to this client" action.
- Egress proxy code is security-critical and permission-gated in `acf-project/ACF_CHARTER.md`.
Related: `[[egress]]`, `[[clients]]`, `[[c2-acf-factory]]`
