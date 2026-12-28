---
id: ADR-010
type: decision
context: runtime
status: Accepted
approver: Gabriel
tags: [adr, runtime, devcontainers, security]
links: ["[[runtime]]", "[[ADR-001-session-containers]]", "[[c2-acf-factory]]"]
updated: 2026-12-21
---

# ADR-010: Build session images from repo devcontainer.json via official CLI, started strictly by the factory

## Context
Client repositories use many different languages, toolchains, and runtimes (e.g., Node 24, Java 21, Go). The factory should not hardcode language knowledge, yet must never allow an untrusted repository's container configuration to execute commands on the host or weaken container isolation.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Use each repository's standard `.devcontainer/devcontainer.json` to define its project environment and build the base image using the official dev container CLI bundled inside the factory. Layer the factory's thin runtime layer on top (pinned Claude Code and Antigravity harnesses, `git` and `gh` wrappers, localhost forwarder, non-root user), built for the host architecture and cached by a hash of the dev container config and harness version. Use `devcontainer.json` strictly for image building: the factory starts every container itself with its own mounts, network, and limits, and ignores or refuses host-reaching or privilege-escalating settings (`initializeCommand`, `privileged`, `capAdd`, extra `mounts`, `runArgs`, host networking, Docker socket, Docker-in-Docker features). Run `postCreateCommand` inside the session as the session user. For repos lacking `devcontainer.json`, start on the profile's default image and offer a one-off setup session to generate `.devcontainer/devcontainer.json` for human review. On build failure, fail closed without falling back to a stale cached image.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Baking language-specific images inside the factory: couples the factory to specific stacks and versions.
- Letting `devcontainer up` start containers directly: executes `initializeCommand` on the host and honours unsafe `runArgs`, mounts, and privileges (`S-21`).

## Consequences
- Any stack with a standard `devcontainer.json` works with zero manual setup once built; subsequent session starts are fast container creates (< 2 s target).
- Hostile repos cannot escape containment via devcontainer config (`S-21`).
- Platform-built folders (`node_modules`, etc.) and package caches live in per-client engine volumes so host and container native builds never collide.
Related: `[[runtime]]`, `[[ADR-001-session-containers]]`, `[[c2-acf-factory]]`
