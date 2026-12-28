---
id: lang-runtime
type: language
context: runtime
status: confirmed
approver: Gabriel
tags: [language, runtime]
links: ["[[c1-acf-factory]]", "[[c2-acf-factory]]", "[[ADR-001-session-containers]]", "[[ADR-003-docker-engine-api]]", "[[ADR-006-supported-platforms]]", "[[ADR-010-devcontainer-images]]"]
updated: 2026-12-21
---

# Runtime ubiquitous language

## Context boundaries
- **Owns:** Container engine discovery, Docker Engine API calls, dev container image builds and caching, per-client volumes and internal networks, service containers, and session compose stacks.
- **Must never:** Know about tickets or clients' business content; never fall back to unsupported engines (e.g., Colima) or stale cached images when a build fails.

## Engine

- **Definition:** The Docker-Engine-API-compatible container service driven by the factory: Docker Desktop on macOS (Apple Silicon), and Docker Engine (rootful or rootless) or Podman on Linux (`x86_64` and `arm64`).
- **Rules and states:** Discovered in order: factory setting, `DOCKER_HOST`, active Docker context, then known socket (`desktop-linux` / `~/.docker/run/docker.sock` on macOS; `/var/run/docker.sock`, rootless socket, or Podman Docker-compatible socket on Linux). On macOS, if Colima or OrbStack is active, the factory refuses to use it and names Docker Desktop's context explicitly. Before starting a session, the factory checks engine free memory against session/service caps and refuses start if it will not fit.
- **Not to be confused with:** A session container or the dev container CLI.
- **Prohibited synonyms:** hypervisor, Colima, VM-driver.
- **Related:** `[[c2-acf-factory]]`, `[[ADR-003-docker-engine-api]]`, `[[ADR-006-supported-platforms]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed

## Login volume

- **Definition:** A named container volume holding one harness account's login credentials (e.g., `login-northwind-claude`, `login-harbor-agy`), mounted only into its own client's sessions.
- **Rules and states:** The factory never stores harness tokens itself; the user logs in once inside a session and the harness writes its token to the volume. A client profile points to one volume per harness. Reusing the same login volume across two clients is permitted only after an explicit warning and is recorded in the audit log. API keys (where used) are kept in macOS Keychain or Linux secret service and passed as environment variables at start, never written to disk.
- **Not to be confused with:** Per-client package cache volumes or host harness config directories (`~/.gemini`, `~/.claude`).
- **Prohibited synonyms:** credential file, shared auth cache.
- **Related:** `[[sessions#Harness|Harness]]`, `[[clients#Client profile|Client profile]]`, `[[audit#Audit log|Audit log]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed

## Dev container file

- **Definition:** A repository's `.devcontainer/devcontainer.json` describing its build environment (base image or Dockerfile plus features), from which the factory builds session images using the bundled official dev container CLI.
- **Rules and states:** Used only to build the image, on top of which the factory adds a thin layer (pinned harnesses, `git` and `gh` wrappers, localhost forwarder, non-root user) built for the host architecture and cached by a hash of the dev container config and harness version. The factory starts containers itself and ignores or refuses host-reaching settings (`initializeCommand`, `privileged`, `capAdd`, extra `mounts`, `runArgs`, host networking, Docker socket, Docker-in-Docker features). Lifecycle commands such as `postCreateCommand` run inside the session as the session user. If missing, the factory uses the profile's default base image and offers a one-off setup session to write `.devcontainer/devcontainer.json` for user review. Build failures fail closed without falling back to a previous cached image.
- **Not to be confused with:** `[[clients#Client profile|Client profile]]` or a runtime Docker Compose file.
- **Prohibited synonyms:** host provisioning script, runtime manifest.
- **Related:** `[[ADR-010-devcontainer-images]]`, `[[c2-acf-factory]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed

## Service container

- **Definition:** A dependency container (such as Postgres, MySQL, or a project's compose stack service) started alongside a session on its private network, reachable by service name only by that session.
- **Rules and states:** Default memory cap is 512 MB per service container (configurable per profile). Removed when the session closes (data volume may persist per client when configured in the profile). If a service container fails to start or is unhealthy, the session starts without it and reports the failure in the pane. Compose stacks refuse host mounts, privileged services, the Docker socket, and host ports outside the profile before starting; restarting or rebuilding a compose service runs through the `[[git-broker#Git broker|Git broker]]` (auto-approved per client).
- **Not to be confused with:** Host-running dependencies (reached via localhost forwarder + egress proxy) or another client's database.
- **Prohibited synonyms:** sidecar-global, shared DB container.
- **Related:** `[[sessions#Session|Session]]`, `[[egress#Egress proxy|Egress proxy]]`, `[[c2-acf-factory]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed
