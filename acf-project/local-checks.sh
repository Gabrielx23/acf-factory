#!/bin/sh
# Project-specific local checks (Go vet/test, UI lint/typecheck/test, optional security suite).
# Invoked by acf/scripts/local-pipeline.sh.

set -eu

RAN=0

# 1. Go backend checks
if [ -f "go.mod" ]; then
  RAN=1
  printf '[local-checks] Running go vet...\n'
  go vet ./...
  printf '[local-checks] Running go test...\n'
  go test ./...
else
  printf '[local-checks] Skipping Go checks (go.mod not created yet).\n'
fi

# 2. React / TypeScript UI checks
if [ -f "ui/package.json" ]; then
  RAN=1
  printf '[local-checks] Running UI checks...\n'
  (
    cd ui
    npm run lint
    npm run typecheck
    npm test -- --run
  )
else
  printf '[local-checks] Skipping UI checks (ui/package.json not created yet).\n'
fi

# 3. Security test suite (opt-in locally when a real container engine is available, or via ACF_RUN_SECURITY_TESTS=1)
if [ "${ACF_RUN_SECURITY_TESTS:-0}" = "1" ] && [ -d "tests/security" ]; then
  RAN=1
  printf '[local-checks] Running security test suite...\n'
  go test -tags=security ./tests/security/...
fi

if [ "$RAN" -eq 0 ]; then
  printf '[local-checks] Greenfield pre-scaffold state; checks will activate once go.mod / ui/package.json exist.\n'
fi
