#!/usr/bin/env bash
#
# Pre-merge gate for promoting the fork (staging -> production). Runs the
# fork-delta suite fastest-first and stops at the first failing layer.
#
#   scripts/pre-merge-check.sh           run all layers (1-4)
#   scripts/pre-merge-check.sh --fast    skip Layer 4 (no live server boot)
#   scripts/pre-merge-check.sh --full    also run the entire upstream test suite
#
# Spec: docs/superpowers/specs/2026-06-07-pre-merge-test-suite-design.md
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

RUN_CHAOS=1
RUN_FULL=0
for arg in "$@"; do
  case "$arg" in
    --fast|--no-chaos) RUN_CHAOS=0 ;;
    --full)            RUN_FULL=1 ;;
    -h|--help)
      grep '^#' "$0" | sed 's/^# \{0,1\}//; 1d'
      exit 0 ;;
    *) echo "unknown option: $arg"; exit 2 ;;
  esac
done

step() { printf '\n\033[1m== %s ==\033[0m\n' "$1"; }

step "Layer 1 — fork-delta integrity"
bash scripts/fork-delta-check.sh

step "Layer 2 — build & vet"
bash scripts/gen-embeds.sh   # VERSION + hls.min.js embeds, with retry on flaky download
go build ./...
# Vet for the production target: upstream's internal/api tests use Linux-only inotify calls,
# and linux/arm64 (the default on an Apple Silicon Mac) needs the rpicamera blob.
GOOS=linux GOARCH=amd64 go vet ./...

step "Layer 3 — custom-feature tests"
go test -race ./internal/streamregistry/ ./internal/cameraaccess/ ./internal/dynamicorigins/
go test -race -run 'TestPathManagerPublisherLimit|TestPathManagerPublishBlocklist|TestPathManagerViewTokenOwner' ./internal/core/
go test -run TestRedactRedisPasswords ./internal/core/
go test -run TestViewTokenOwnerCheckRequirements ./internal/conf/
go test -race -run 'TestJWKS' ./internal/auth/

if [ "$RUN_FULL" -eq 1 ]; then
  step "Layer 2b — full upstream test suite"
  # Mirror upstream's core/non-core split so integration servers don't collide
  # on ports. Skip TestDefaultConfFile — the fork's mediamtx.yml is a deployment
  # config, not the upstream "equals defaults" sample it asserts against.
  go test -skip 'TestDefaultConfFile' $(go list ./internal/... | grep -v /core)
  go test ./internal/core
fi

if [ "$RUN_CHAOS" -eq 1 ]; then
  step "Layer 4 — live RTMP chaos"
  bash scripts/run-chaos.sh
else
  printf '\n(skipping Layer 4 chaos — --fast)\n'
fi

printf '\n\033[1;32mPRE-MERGE CHECK PASSED\033[0m\n'
