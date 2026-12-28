# syntax=docker/dockerfile:1
ARG BASE_IMAGE=debian:bookworm-slim

FROM golang:1.26-alpine AS helper-build
ARG TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY cmd/factory-helper ./cmd/factory-helper
COPY cmd/factory-forwarder ./cmd/factory-forwarder
RUN ARCH="${TARGETARCH:-$(go env GOARCH)}" && \
    CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -trimpath -ldflags="-s -w" -o /out/factory-helper ./cmd/factory-helper && \
    CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -trimpath -ldflags="-s -w" -o /out/factory-forwarder ./cmd/factory-forwarder

FROM debian:bookworm-slim AS harness-fetch
ARG CLAUDE_VERSION=2.1.352
ARG AGY_BUILD=1.6.1-5833254750781440
RUN set -eu; \
    export DEBIAN_FRONTEND=noninteractive; \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl tar gzip && rm -rf /var/lib/apt/lists/*; \
    case "$(uname -m)" in \
      aarch64|arm64) \
        CLAUDE_PLAT=linux-arm64; CLAUDE_SHA256=c8cb45c2b0d99c8ff8c8d5c82bee3164a367da500de74635afb656278edf8588; \
        AGY_SUB=linux-arm/cli_linux_arm64.tar.gz; AGY_SHA512=285b61051acd1d6ff45caf837e7ec8c967fd19ebaae3f9f497f1e1518d90c7eed0cff59a5d210d59f52488655868e405f4fef4cd3d9c9908cd7288edf75cd474 ;; \
      x86_64|amd64) \
        CLAUDE_PLAT=linux-x64; CLAUDE_SHA256=8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa; \
        AGY_SUB=linux-x64/cli_linux_x64.tar.gz; AGY_SHA512=30b9f46b8d3574f6b264ea4599d98ef026e32b46e0bcb1605221d8e2796968adf7ab5e5fafefde73719bca5fc3cc481fdc2716061d0463c76961533e3ebcf2c0 ;; \
      *) echo "error: unsupported arch $(uname -m)" >&2; exit 1 ;; \
    esac; \
    mkdir -p /out; \
    curl -fsSL "https://downloads.claude.ai/claude-code-releases/${CLAUDE_VERSION}/${CLAUDE_PLAT}/claude" -o /out/claude; \
    printf '%s  /out/claude\n' "${CLAUDE_SHA256}" | sha256sum -c -; \
    chmod 0755 /out/claude; \
    curl -fsSL "https://storage.googleapis.com/antigravity-public/antigravity-cli/${AGY_BUILD}/${AGY_SUB}" -o /tmp/agy.tar.gz; \
    printf '%s  /tmp/agy.tar.gz\n' "${AGY_SHA512}" | sha512sum -c -; \
    tar -xzf /tmp/agy.tar.gz -O antigravity > /out/agy; \
    chmod 0755 /out/agy; \
    rm -f /tmp/agy.tar.gz

FROM ${BASE_IMAGE}
USER root

ARG SESSION_USER=agent
ARG SESSION_UID=1000
ARG SESSION_GID=1000
ARG SESSION_HOME=/home/agent

RUN set -eu; \
    case "${SESSION_UID}" in ""|0*|*[!0-9]*) echo "error: SESSION_UID must be a positive numeric UID without leading zeros (ADR-001)" >&2; exit 1 ;; esac; \
    case "${SESSION_GID}" in ""|0*|*[!0-9]*) echo "error: SESSION_GID must be a positive numeric GID without leading zeros (ADR-001)" >&2; exit 1 ;; esac; \
    CLEAN_HOME="$(printf '%s' "${SESSION_HOME}" | sed 's:/*$::')"; \
    case "${CLEAN_HOME}" in ""|/root|/root/*|*[!a-zA-Z0-9._/-]*|*..*|[!/]*) echo "error: invalid SESSION_HOME ${SESSION_HOME} (must be non-root absolute path)" >&2; exit 1 ;; esac; \
    if [ -f /lib/libc.musl-x86_64.so.1 ] || [ -f /lib/libc.musl-aarch64.so.1 ] || (ldd /bin/ls 2>&1 | grep -q musl); then \
      echo "error: musl/Alpine base images are unsupported in Phase 1 (Antigravity CLI requires glibc); use a glibc-based devcontainer image such as Debian or Ubuntu" >&2; \
      exit 1; \
    fi; \
    if command -v apt-get >/dev/null 2>&1; then \
      export DEBIAN_FRONTEND=noninteractive; \
      apt-get update && apt-get install -y --no-install-recommends ca-certificates bash git && rm -rf /var/lib/apt/lists/*; \
    elif command -v dnf >/dev/null 2>&1; then \
      dnf install -y ca-certificates bash git && dnf clean all; \
    elif command -v microdnf >/dev/null 2>&1; then \
      microdnf install -y ca-certificates bash git && microdnf clean all; \
    fi; \
    command -v update-ca-certificates >/dev/null 2>&1 && update-ca-certificates || true; \
    for bin in bash git; do \
      command -v "${bin}" >/dev/null 2>&1 || { echo "error: required runtime tool missing: ${bin}" >&2; exit 1; }; \
    done; \
    git config --system --add safe.directory '*'; \
    EXISTING_HOME=""; \
    if getent passwd "${SESSION_UID}" >/dev/null 2>&1; then \
      EXISTING_HOME="$(getent passwd "${SESSION_UID}" | cut -d: -f6)"; \
    else \
      getent group "${SESSION_GID}" >/dev/null 2>&1 || groupadd -g "${SESSION_GID}" "${SESSION_USER}"; \
      useradd -m -u "${SESSION_UID}" -g "${SESSION_GID}" -d "${SESSION_HOME}" -s /bin/bash "${SESSION_USER}"; \
    fi; \
    for hdir in "${SESSION_HOME}" "${EXISTING_HOME}"; do \
      [ -n "${hdir}" ] || continue; \
      ch="$(printf '%s' "${hdir}" | sed 's:/*$::')"; \
      case "${ch}" in ""|/root|/root/*|[!/]*) echo "error: refusing unsafe session home ${hdir}" >&2; exit 1 ;; esac; \
      mkdir -p "${hdir}/.claude" "${hdir}/.gemini" "${hdir}/.cache"; \
      chown "${SESSION_UID}:${SESSION_GID}" "${hdir}" "${hdir}/.claude" "${hdir}/.gemini" "${hdir}/.cache"; \
      chmod 0700 "${hdir}/.claude" "${hdir}/.gemini" "${hdir}/.cache"; \
    done; \
    mkdir -p /work; \
    chown "${SESSION_UID}:${SESSION_GID}" /work; \
    find / -xdev -type f -perm /6000 -exec chmod a-s {} + 2>/dev/null || true

COPY --from=harness-fetch /out/claude /usr/local/bin/claude
COPY --from=harness-fetch /out/agy /usr/local/bin/agy
COPY --from=helper-build /out/factory-helper /usr/local/factory/bin/factory-helper
COPY --from=helper-build /out/factory-forwarder /usr/local/factory/bin/factory-forwarder
RUN printf '%s\n' \
      '#!/bin/sh' \
      'set -eu' \
      'if [ -n "${ACF_HOST_PORTS:-}${ACF_PORT_FORWARDS:-}" ] && [ -x /usr/local/factory/bin/factory-forwarder ]; then' \
      '  rm -f /tmp/factory-forwarder.ready' \
      '  /usr/local/factory/bin/factory-forwarder --ready-file /tmp/factory-forwarder.ready >/tmp/factory-forwarder.log 2>&1 &' \
      '  fwd_pid=$!' \
      '  i=0' \
      '  while [ ! -f /tmp/factory-forwarder.ready ] && kill -0 "$fwd_pid" 2>/dev/null && [ "$i" -lt 50 ]; do' \
      '    sleep 0.05' \
      '    i=$((i + 1))' \
      '  done' \
      '  if [ ! -f /tmp/factory-forwarder.ready ] || ! kill -0 "$fwd_pid" 2>/dev/null; then' \
      '    kill "$fwd_pid" 2>/dev/null || true' \
      '    echo "error: factory-forwarder failed to start" >&2' \
      '    if [ -f /tmp/factory-forwarder.log ]; then cat /tmp/factory-forwarder.log >&2; fi' \
      '    exit 1' \
      '  fi' \
      'fi' \
      'if [ "$#" -gt 0 ]; then' \
      '  exec "$@"' \
      'fi' \
      'exec /bin/bash' \
      > /usr/local/factory/bin/factory-entrypoint && \
    chown root:root /usr/local/bin/claude /usr/local/bin/agy /usr/local/factory/bin/factory-helper /usr/local/factory/bin/factory-forwarder /usr/local/factory/bin/factory-entrypoint && \
    chmod 0755 /usr/local/bin/claude /usr/local/bin/agy /usr/local/factory/bin/factory-helper /usr/local/factory/bin/factory-forwarder /usr/local/factory/bin/factory-entrypoint && \
    ln -sf /usr/local/factory/bin/factory-helper /usr/local/factory/bin/git && \
    ln -sf /usr/local/factory/bin/factory-helper /usr/local/factory/bin/gh

ENV PATH="/usr/local/factory/bin:${PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}" \
    HOME="${SESSION_HOME}" \
    CLAUDE_CONFIG_DIR="${SESSION_HOME}/.claude" \
    DISABLE_UPDATES="1" \
    DISABLE_AUTOUPDATER="1" \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC="1" \
    AGY_CLI_DISABLE_AUTO_UPDATE="true"

WORKDIR /work
USER ${SESSION_UID}:${SESSION_GID}
ENTRYPOINT ["/usr/local/factory/bin/factory-entrypoint"]
