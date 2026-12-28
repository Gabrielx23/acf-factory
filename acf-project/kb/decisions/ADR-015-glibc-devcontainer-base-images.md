---
id: ADR-015
type: decision
context: runtime
status: Accepted
approver: Gabriel
tags: [adr, runtime, devcontainers, platforms]
links: ["[[runtime]]", "[[ADR-006-supported-platforms]]", "[[ADR-007-phase1-harnesses]]", "[[ADR-010-devcontainer-images]]", "[[c2-acf-factory]]"]
updated: 2026-12-22
---

# ADR-015: Phase 1 devcontainer base images require glibc (fail closed on musl/Alpine)

## Context
During `SPIKE-01` (2026-12-21), both Phase 1 harnesses (`claude` and `agy`) shipped Linux `glibc` and `musl` binaries. On 2026-12-22 during `T-03` container build verification, upstream Antigravity CLI withdrew Linux `musl` support: `https://antigravity.google/cli/install.sh` now explicitly rejects musl (`Antigravity CLI requires a glibc-based Linux distribution; musl libc (e.g., Alpine Linux) is not supported`), `manifests/linux_{arm64,amd64}_musl.json` return HTTP 404, and the `1.6.1-5833254750781440` and `1.6.2-5702762789470208` musl tarballs on `storage.googleapis.com` return HTTP 404. Both harnesses continue to ship checksum-verified `linux/arm64` and `linux/amd64` `glibc` binaries, and Phase 1 requires both harnesses in every session image to support cross-family blind review (`ADR-007`, `ADR-013`).
Evidence: `acf-project/blueprints/tickets/T-03-factory-container-layer.md`, `acf-project/blueprints/spikes/SPIKE-01-harness-pinning.md`, live upstream verification on 2026-12-22, `person: Gabriel`

## Decision
Require `glibc`-based Linux devcontainer base images (such as Debian, Ubuntu, or Fedora) for Phase 1 session images on `linux/arm64` and `linux/amd64`. Detect `musl` (e.g., Alpine Linux) in both the factory container layer build (`container/factory-layer/Dockerfile`) and `internal/runtime` (`LayerSpec.Validate`) and fail closed with an actionable error message instructing the user to select a `glibc`-based devcontainer image.
Evidence: `acf-project/blueprints/tickets/T-03-factory-container-layer.md`, `person: Gabriel`

## Alternatives rejected
- Installing `claude` only on Alpine/`musl` and omitting `agy`: breaks Phase 1's dual-harness guarantee (`ADR-007`) and prevents cross-family local blind review (`ADR-013`) on Alpine repositories.
- Adding `gcompat` or unofficial glibc-compatibility shims on Alpine: fragile for native binaries explicitly rejected by upstream `agy`, increases maintenance risk, and violates KISS and fail-closed principles.

## Consequences
- Every built Phase 1 session image reliably includes both pinned harnesses (`claude` and `agy`) with verifiable upstream digests.
- Repositories whose `.devcontainer/devcontainer.json` uses an Alpine/`musl` base image fail closed during image build with a clear remediation message instead of silently degrading or failing mid-session.
- If upstream Antigravity CLI restores official `musl` builds in a future release, this decision can be superseded cleanly without changing the factory layer architecture.
Related: `[[runtime]]`, `[[ADR-006-supported-platforms]]`, `[[ADR-007-phase1-harnesses]]`, `[[ADR-010-devcontainer-images]]`, `[[c2-acf-factory]]`
