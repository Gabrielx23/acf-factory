#!/usr/bin/env bash
# ACF Factory — one-command installer (100% Docker build).
# Works both remotely (`curl ... | bash`) and from a local checkout (`./install.sh`).
# Requires no local Go, Node, or npm on the host: checks Docker and git, builds
# the embedded Web UI and single `factory` binary inside Docker, extracts it
# with its default <install-dir>/data directory and bundled ACF, creates a PATH
# wrapper, and builds the required local container images.

set -euo pipefail

REPO_URL="${ACF_FACTORY_REPO:-https://github.com/Gabrielx23/acf-factory.git}"
REPO_REF="${ACF_FACTORY_REF:-main}"
INSTALL_DIR="${ACF_FACTORY_HOME:-$HOME/.acf-factory}"
BIN_DIR="${ACF_FACTORY_BIN_DIR:-$HOME/.local/bin}"
NO_BIN_LINK=0
SKIP_IMAGES=0
CHECK_ONLY=0
AUTO_START=0
NO_COLOR_FLAG=0

BUILDER_IMAGE="acf-factory-builder:local"
EGRESS_IMAGE="acf-factory-egress:local"
HARNESS_IMAGE="acf-factory-harness:local"

HOST_OS=""
HOST_ARCH=""
INSTALL_MODE="remote"
REPO_ROOT=""

SCRIPT_SOURCE="${BASH_SOURCE[0]:-}"
if [ -n "$SCRIPT_SOURCE" ] && [ -f "$SCRIPT_SOURCE" ]; then
  SCRIPT_DIR="$(cd "$(dirname "$SCRIPT_SOURCE")" && pwd)"
  if [ -f "$SCRIPT_DIR/go.mod" ] && [ -d "$SCRIPT_DIR/cmd/factory" ] && [ -f "$SCRIPT_DIR/ui/package.json" ]; then
    INSTALL_MODE="local"
    REPO_ROOT="$SCRIPT_DIR"
  fi
fi

CLEANUP_CID=""
CLEANUP_DIRS=()
CLEANUP_FILES=()

cleanup_all() {
  local item
  if [ -n "${CLEANUP_CID:-}" ]; then
    docker rm -f "$CLEANUP_CID" >/dev/null 2>&1 || true
    CLEANUP_CID=""
  fi
  for item in ${CLEANUP_FILES[@]+"${CLEANUP_FILES[@]}"}; do
    [ -n "$item" ] && rm -f "$item"
  done
  for item in ${CLEANUP_DIRS[@]+"${CLEANUP_DIRS[@]}"}; do
    [ -n "$item" ] && rm -rf "$item"
  done
}
trap cleanup_all EXIT

usage() {
  cat <<'EOF'
ACF Factory — Installer (100% Docker build)

One-line install:
  curl -fsSL https://raw.githubusercontent.com/Gabrielx23/acf-factory/main/install.sh | bash

Usage:
  ./install.sh [options]
  curl -fsSL https://raw.githubusercontent.com/Gabrielx23/acf-factory/main/install.sh | bash -s -- [options]

Options:
  --repo URL        Git repository URL when installing remotely
                    (default: $ACF_FACTORY_REPO or https://github.com/Gabrielx23/acf-factory.git)
  --ref REF         Git branch or tag when installing remotely
                    (default: $ACF_FACTORY_REF or main)
  --dir PATH        Install root for binary and default data/ dir
                    (default: $ACF_FACTORY_HOME or ~/.acf-factory)
  --bin-dir PATH    Directory for the `factory` PATH wrapper script
                    (default: $ACF_FACTORY_BIN_DIR or ~/.local/bin)
  --no-bin-link     Do not create the wrapper script in --bin-dir
  --skip-images     Skip building runtime Docker images (still builds binary in Docker)
  --check-only      Run dependency preflight checks only (no changes)
  --start           Start `factory serve` immediately after installing
  --no-color        Disable ANSI colors
  -h, --help        Show this help message

Examples:
  curl -fsSL https://raw.githubusercontent.com/Gabrielx23/acf-factory/main/install.sh | bash
  curl -fsSL https://raw.githubusercontent.com/Gabrielx23/acf-factory/main/install.sh | bash -s -- --check-only
  ./install.sh
  ./install.sh --dir "$HOME/apps/acf-factory" --start
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --repo)
      [ "$#" -ge 2 ] || { echo "error: --repo requires a URL" >&2; exit 2; }
      REPO_URL="$2"
      shift 2
      ;;
    --repo=*)
      REPO_URL="${1#*=}"
      shift
      ;;
    --ref)
      [ "$#" -ge 2 ] || { echo "error: --ref requires a branch or tag" >&2; exit 2; }
      REPO_REF="$2"
      shift 2
      ;;
    --ref=*)
      REPO_REF="${1#*=}"
      shift
      ;;
    --dir)
      [ "$#" -ge 2 ] || { echo "error: --dir requires a path" >&2; exit 2; }
      INSTALL_DIR="$2"
      shift 2
      ;;
    --dir=*)
      INSTALL_DIR="${1#*=}"
      shift
      ;;
    --bin-dir)
      [ "$#" -ge 2 ] || { echo "error: --bin-dir requires a path" >&2; exit 2; }
      BIN_DIR="$2"
      shift 2
      ;;
    --bin-dir=*)
      BIN_DIR="${1#*=}"
      shift
      ;;
    --no-bin-link)
      NO_BIN_LINK=1
      shift
      ;;
    --skip-images)
      SKIP_IMAGES=1
      shift
      ;;
    --check-only)
      CHECK_ONLY=1
      shift
      ;;
    --start)
      AUTO_START=1
      shift
      ;;
    --no-color)
      NO_COLOR_FLAG=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown option '$1' (run with --help)" >&2
      exit 2
      ;;
  esac
done

# ACF flat yellow-and-ink ANSI styling (disabled when non-TTY or NO_COLOR set).
if [ "$NO_COLOR_FLAG" -eq 0 ] && [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
  C_RESET=$'\033[0m'
  C_BOLD=$'\033[1m'
  C_YELLOW=$'\033[38;2;255;214;0m'
  C_BG_YELLOW=$'\033[48;2;255;214;0m\033[38;2;17;17;17m\033[1m'
  C_MUTED=$'\033[38;5;244m'
  C_RED=$'\033[1;31m'
  C_GREEN=$'\033[1;32m'
else
  C_RESET=""
  C_BOLD=""
  C_YELLOW=""
  C_BG_YELLOW=""
  C_MUTED=""
  C_RED=""
  C_GREEN=""
fi

ok()   { printf '  %s[OK]%s   %s\n'   "$C_GREEN"  "$C_RESET" "$1"; }
warn() { printf '  %s[WARN]%s %s\n'   "$C_YELLOW" "$C_RESET" "$1"; }
fail() { printf '  %s[FAIL]%s %s\n'   "$C_RED"    "$C_RESET" "$1"; }
skip() { printf '  %s[SKIP]%s %s\n'   "$C_MUTED"  "$C_RESET" "$1"; }
step() { printf '\n%s[%s]%s %s%s%s\n' "$C_BG_YELLOW" "$1" "$C_RESET" "$C_BOLD" "$2" "$C_RESET"; }

duration_fmt() {
  local secs="$1"
  if [ "$secs" -lt 60 ]; then
    printf '%ds' "$secs"
  else
    printf '%dm%02ds' "$((secs / 60))" "$((secs % 60))"
  fi
}

BUNDLED_ACF_VERSION="unknown"
read_bundled_acf_version() {
  if [ -n "$REPO_ROOT" ] && [ -f "$REPO_ROOT/internal/acf/bundle/acf/VERSION" ]; then
    BUNDLED_ACF_VERSION="$(tr -d '[:space:]' < "$REPO_ROOT/internal/acf/bundle/acf/VERSION")"
  fi
}
read_bundled_acf_version

print_banner() {
  printf '%s==============================================================%s\n' "$C_YELLOW" "$C_RESET"
  printf '%s  ACF FACTORY // INSTALLER%s\n' "$C_BOLD" "$C_RESET"
  if [ "$INSTALL_MODE" = "local" ]; then
    printf '%s  Bundled ACF: v%s  |  Mode: local checkout (Docker build)%s\n' "$C_MUTED" "$BUNDLED_ACF_VERSION" "$C_RESET"
  else
    printf '%s  Ref: %s  |  Mode: remote clone (Docker build)%s\n' "$C_MUTED" "$REPO_REF" "$C_RESET"
  fi
  printf '%s==============================================================%s\n' "$C_YELLOW" "$C_RESET"
}

MISSING_ERRORS=()

record_fail() {
  local msg="$1"
  local hint="${2:-}"
  fail "$msg"
  if [ -n "$hint" ]; then
    MISSING_ERRORS+=("$msg — $hint")
  else
    MISSING_ERRORS+=("$msg")
  fi
}

validate_repo_layout() {
  local req_paths=(
    "go.mod"
    "go.sum"
    "cmd/factory"
    "ui/package.json"
    "ui/package-lock.json"
    "ui/embed.go"
    "container/egress-proxy/Dockerfile"
    "container/factory-layer/Dockerfile"
    "internal/acf/bundle/acf/VERSION"
    "internal/acf/bundle/acf/CONTRACT.md"
  )
  local missing_repo=0
  local rel
  for rel in "${req_paths[@]}"; do
    if [ ! -e "$REPO_ROOT/$rel" ]; then
      record_fail "Missing repo file: $rel" "check your checkout or --repo / --ref values"
      missing_repo=1
    fi
  done
  if [ "$missing_repo" -eq 0 ]; then
    ok "Repository layout verified ($REPO_ROOT)"
  fi

  read_bundled_acf_version
  if [ -f "$REPO_ROOT/acf/VERSION" ] && [ -f "$REPO_ROOT/internal/acf/bundle/acf/VERSION" ]; then
    local root_acf_ver
    root_acf_ver="$(tr -d '[:space:]' < "$REPO_ROOT/acf/VERSION")"
    if [ "$root_acf_ver" = "$BUNDLED_ACF_VERSION" ]; then
      ok "Bundled ACF v$BUNDLED_ACF_VERSION matches repo acf/VERSION"
    else
      warn "Bundled ACF v$BUNDLED_ACF_VERSION differs from repo acf/VERSION v$root_acf_ver"
    fi
  elif [ -f "$REPO_ROOT/internal/acf/bundle/acf/VERSION" ]; then
    ok "Bundled ACF v$BUNDLED_ACF_VERSION present"
  fi
  return "$missing_repo"
}

check_deps() {
  step "1/3" "Preflight dependency checks"

  if [ "$INSTALL_MODE" = "local" ]; then
    validate_repo_layout || true
  else
    ok "Source: $REPO_URL (ref: $REPO_REF)"
  fi

  # OS & architecture (handle Rosetta shells on Apple Silicon)
  local os_name arch_name
  os_name="$(uname -s)"
  arch_name="$(uname -m)"
  case "$os_name" in
    Darwin)
      HOST_OS="darwin"
      if [ "$arch_name" = "arm64" ] || [ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" = "1" ]; then
        HOST_ARCH="arm64"
        ok "Platform: macOS Apple Silicon (target: darwin/arm64)"
      else
        HOST_ARCH="amd64"
        warn "Platform: macOS Intel (target: darwin/amd64) — Phase 1 targets Apple Silicon (arm64)"
      fi
      ;;
    Linux)
      HOST_OS="linux"
      case "$arch_name" in
        x86_64|amd64)
          HOST_ARCH="amd64"
          ;;
        aarch64|arm64)
          HOST_ARCH="arm64"
          ;;
        *)
          record_fail "Unsupported Linux architecture: $arch_name" "supported: x86_64/amd64 or arm64/aarch64"
          ;;
      esac
      if [ -n "$HOST_ARCH" ]; then
        warn "Platform: Linux (target: linux/$HOST_ARCH) — Linux support is planned (Phase 2 hardening pending)"
      fi
      ;;
    *)
      record_fail "Unsupported platform: $os_name/$arch_name" "supported: macOS Apple Silicon (arm64); Linux/Windows planned"
      ;;
  esac

  # git (used on host by the host-side git broker per ADR-005, and for remote cloning)
  if command -v git >/dev/null 2>&1; then
    ok "git: $(git --version | head -n1)"
  else
    record_fail "git not found" "install Git (macOS: xcode-select --install)"
  fi

  # Docker engine (always required — UI, binary, and runtime images all build in Docker)
  if ! command -v docker >/dev/null 2>&1; then
    record_fail "docker CLI not found" "install Docker Desktop from https://www.docker.com/products/docker-desktop/"
  else
    local dinfo=""
    if dinfo="$(docker info --format '{{.OperatingSystem}}|{{.ServerVersion}}|{{.MemTotal}}' 2>/dev/null)"; then
      local d_os d_ver d_mem d_gb d_lower
      d_os="$(printf '%s' "$dinfo" | cut -d'|' -f1)"
      d_ver="$(printf '%s' "$dinfo" | cut -d'|' -f2)"
      d_mem="$(printf '%s' "$dinfo" | cut -d'|' -f3)"
      d_lower="$(printf '%s' "$d_os" | tr '[:upper:]' '[:lower:]')"
      if [[ "$d_lower" == *colima* || "$d_lower" == *orbstack* ]]; then
        record_fail "Unsupported container engine: $d_os" "ACF Factory Phase 1 refuses Colima/OrbStack; switch to Docker Desktop"
      else
        d_gb=0
        if [[ "$d_mem" =~ ^[0-9]+$ ]] && [ "$d_mem" -gt 0 ]; then
          d_gb="$((d_mem / 1024 / 1024 / 1024))"
        fi
        ok "docker: $d_os v$d_ver (${d_gb} GB RAM allocated)"
        if [ "$d_gb" -gt 0 ] && [ "$d_gb" -lt 8 ]; then
          warn "Docker engine has only ${d_gb} GB RAM allocated (recommend >= 8 GB on a 16 GB host)"
        fi
      fi
    else
      record_fail "Docker daemon is not reachable" "start Docker Desktop and wait until it is running"
    fi
  fi

  if [ "${#MISSING_ERRORS[@]}" -gt 0 ]; then
    printf '\n%sPreflight failed — resolve the following before installing:%s\n' "$C_RED" "$C_RESET"
    local item
    for item in "${MISSING_ERRORS[@]}"; do
      printf '  - %s\n' "$item"
    done
    exit 1
  fi
}

prepare_source() {
  if [ "$INSTALL_MODE" = "local" ]; then
    return 0
  fi

  local src_tmp clone_dir
  src_tmp="$(mktemp -d "${TMPDIR:-/tmp}/acf-factory-src.XXXXXX")"
  CLEANUP_DIRS+=("$src_tmp")
  clone_dir="$src_tmp/repo"

  printf '\n  Cloning %s (ref: %s)...\n' "$REPO_URL" "$REPO_REF"
  if ! git clone --depth 1 --branch "$REPO_REF" "$REPO_URL" "$clone_dir"; then
    fail "Failed to clone $REPO_URL (ref: $REPO_REF)"
    exit 1
  fi

  REPO_ROOT="$clone_dir"
  if ! validate_repo_layout; then
    fail "Cloned repository is missing required files"
    exit 1
  fi
}

install_binary_in_docker() {
  step "2/3" "Factory executable & embedded Web UI (built in Docker)"
  local t0
  t0="$(date +%s)"

  mkdir -p "$INSTALL_DIR"
  mkdir -p "$INSTALL_DIR/data"
  chmod 700 "$INSTALL_DIR/data"

  local tmp_dir tmp_df tmp_bin
  tmp_dir="$(mktemp -d "${TMPDIR:-/tmp}/acf-factory-build.XXXXXX")"
  CLEANUP_DIRS+=("$tmp_dir")
  tmp_df="$tmp_dir/Dockerfile"
  tmp_bin="$INSTALL_DIR/factory.tmp.$$"
  CLEANUP_FILES+=("$tmp_bin")

  cat > "$tmp_df" <<'EOF'
FROM node:22-alpine AS ui-build
WORKDIR /src/ui
COPY ui/package.json ui/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY ui/ ./
RUN npm run build

FROM golang:1.26-alpine AS host-build
ARG HOST_OS
ARG HOST_ARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY ui/embed.go ./ui/embed.go
COPY --from=ui-build /src/ui/dist ./ui/dist
RUN CGO_ENABLED=0 GOOS="${HOST_OS}" GOARCH="${HOST_ARCH}" \
    go build -trimpath -ldflags="-s -w" -o /out/factory ./cmd/factory

FROM scratch
COPY --from=host-build /out/factory /factory
ENTRYPOINT ["/factory"]
EOF

  printf '  Building %s for %s/%s (UI + Go inside Docker)...\n' "$BUILDER_IMAGE" "$HOST_OS" "$HOST_ARCH"
  if ! (cd "$REPO_ROOT" && docker build -f "$tmp_df" --build-arg "HOST_OS=$HOST_OS" --build-arg "HOST_ARCH=$HOST_ARCH" -t "$BUILDER_IMAGE" .); then
    fail "Failed to build $BUILDER_IMAGE"
    printf '  Tip: if Docker Desktop hung on docker-credential-desktop, retry with:\n'
    printf '       DOCKER_CONFIG="$(mktemp -d)" bash install.sh\n'
    exit 1
  fi

  CLEANUP_CID="$(docker create "$BUILDER_IMAGE")"
  docker cp "$CLEANUP_CID:/factory" "$tmp_bin"
  docker rm -f "$CLEANUP_CID" >/dev/null 2>&1 || true
  CLEANUP_CID=""
  chmod 755 "$tmp_bin"
  mv "$tmp_bin" "$INSTALL_DIR/factory"
  rm -rf "$tmp_dir"

  if [ ! -x "$INSTALL_DIR/factory" ]; then
    fail "Installed binary missing or not executable: $INSTALL_DIR/factory"
    exit 1
  fi
  ok "Installed executable: $INSTALL_DIR/factory ($HOST_OS/$HOST_ARCH, $(duration_fmt $(( $(date +%s) - t0 ))))"
  ok "Default data directory: $INSTALL_DIR/data (mode 0700)"
  ok "Embedded ACF bundle: v$BUNDLED_ACF_VERSION (available automatically on install/upgrade)"

  if [ "$NO_BIN_LINK" -eq 1 ]; then
    skip "Skipped PATH wrapper (--no-bin-link)"
  else
    mkdir -p "$BIN_DIR"
    local wrapper="$BIN_DIR/factory"
    # Wrapper preserves os.Executable() == $INSTALL_DIR/factory so default data/ stays next to it.
    cat > "$wrapper" <<EOF
#!/bin/sh
exec "$INSTALL_DIR/factory" "\$@"
EOF
    chmod 755 "$wrapper"
    ok "Created PATH wrapper: $wrapper -> $INSTALL_DIR/factory"
  fi
}

build_images() {
  step "3/3" "Local container images"
  if [ "$SKIP_IMAGES" -eq 1 ]; then
    skip "Skipped runtime Docker image builds (--skip-images)"
    return 0
  fi

  local t0
  t0="$(date +%s)"
  printf '  Building %s...\n' "$EGRESS_IMAGE"
  if ! (cd "$REPO_ROOT" && docker build -f container/egress-proxy/Dockerfile -t "$EGRESS_IMAGE" .); then
    fail "Failed to build $EGRESS_IMAGE"
    printf '  Tip: if Docker Desktop hung on docker-credential-desktop, retry with:\n'
    printf '       DOCKER_CONFIG="$(mktemp -d)" bash install.sh\n'
    exit 1
  fi
  ok "Built $EGRESS_IMAGE"

  printf '  Building %s...\n' "$HARNESS_IMAGE"
  if ! (cd "$REPO_ROOT" && docker build -f container/factory-layer/Dockerfile -t "$HARNESS_IMAGE" .); then
    fail "Failed to build $HARNESS_IMAGE"
    printf '  Tip: if Docker Desktop hung on docker-credential-desktop, retry with:\n'
    printf '       DOCKER_CONFIG="$(mktemp -d)" bash install.sh\n'
    exit 1
  fi
  ok "Built $HARNESS_IMAGE (total image step: $(duration_fmt $(( $(date +%s) - t0 ))))"
}

print_summary() {
  printf '\n%s==============================================================%s\n' "$C_YELLOW" "$C_RESET"
  printf '%s  INSTALL COMPLETE%s\n' "$C_BOLD" "$C_RESET"
  printf '%s==============================================================%s\n' "$C_YELLOW" "$C_RESET"
  printf '  Executable:   %s/factory (%s/%s)\n' "$INSTALL_DIR" "$HOST_OS" "$HOST_ARCH"
  printf '  Data dir:     %s/data\n' "$INSTALL_DIR"
  printf '  Bundled ACF:  v%s\n' "$BUNDLED_ACF_VERSION"
  if [ "$NO_BIN_LINK" -eq 0 ]; then
    printf '  PATH wrapper: %s/factory\n' "$BIN_DIR"
  fi
  if [ "$SKIP_IMAGES" -eq 0 ]; then
    printf '  Images:       %s, %s\n' "$EGRESS_IMAGE" "$HARNESS_IMAGE"
  fi

  local start_cmd="\"$INSTALL_DIR/factory\" serve"
  if [ "$NO_BIN_LINK" -eq 0 ]; then
    case ":$PATH:" in
      *":$BIN_DIR:"*)
        start_cmd="factory serve"
        ;;
      *)
        printf '\n  %sAdd %s to your PATH (optional):%s\n' "$C_YELLOW" "$BIN_DIR" "$C_RESET"
        printf '    export PATH="%s:$PATH"\n' "$BIN_DIR"
        ;;
    esac
  fi

  printf '\n  %sStart ACF Factory:%s\n' "$C_BOLD" "$C_RESET"
  printf '    %s\n' "$start_cmd"
  printf '  Your browser will open automatically (pass --no-open to disable).\n\n'
}

main() {
  print_banner
  check_deps

  if [ "$CHECK_ONLY" -eq 1 ]; then
    printf '\n%sAll preflight checks passed (--check-only; no files changed).%s\n' "$C_GREEN" "$C_RESET"
    exit 0
  fi

  prepare_source
  install_binary_in_docker
  build_images
  print_summary

  if [ "$AUTO_START" -eq 1 ]; then
    printf 'Starting factory serve...\n'
    exec "$INSTALL_DIR/factory" serve
  fi
}

main "$@"
