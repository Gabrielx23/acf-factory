---
id: ADR-006
type: decision
context: runtime
status: "Superseded by [[ADR-020-phase1-macos-only]]"
approver: Gabriel
tags: [adr, platforms, scope]
links: ["[[runtime]]", "[[ADR-003-docker-engine-api]]", "[[ADR-020-phase1-macos-only]]", "[[c1-acf-factory]]"]
updated: 2026-12-27
---

# ADR-006: Phase 1 supported platforms and hardware floor

> **Status note (2026-12-27):** Phase 1 platform scope was narrowed to macOS Apple Silicon (`arm64`) with Docker Desktop only by `[[ADR-020-phase1-macos-only]]`. Existing Linux/Podman code is retained; Linux hardening and exit-gate verification are deferred to `acf-project/blueprints/bp-2-linux-hardening.md`.

## Context
Phase 1 needs a clear, testable platform matrix for container engines, image architectures, secret stores, and memory budgets without spreading effort across Windows/WSL2 quirks or under-powered hardware.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Decision
Support macOS on Apple Silicon (`arm64`) with Docker Desktop, and Linux (`x86_64` and `arm64`) with Docker Engine (rootful or rootless) or Podman. Set 16 GB RAM as the minimum supported machine specification. Do not support Windows in phase 1.
Evidence: `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`

## Alternatives rejected
- Windows support in phase 1: excluded to avoid WSL2, path translation, socket, and secret-store divergence before core isolation is proven.
- Supporting sub-16 GB machines: insufficient headroom to run multiple 2 GB session containers, service containers, and normal developer tools concurrently.

## Consequences
- Factory container layers and dev container images are built and tested for `arm64` and `amd64`.
- Secret storage integrates with macOS Keychain and the Linux secret service (`T-22`).
- Exit gate verification runs on Docker Desktop (Apple Silicon) and Docker Engine + rootless Podman (Linux `x86_64` and `arm64`).
Related: `[[runtime]]`, `[[ADR-003-docker-engine-api]]`, `[[ADR-020-phase1-macos-only]]`, `[[c1-acf-factory]]`
