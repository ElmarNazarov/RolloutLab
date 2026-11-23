#!/usr/bin/env bash
# Run a Go command inside the pinned Go toolchain container. Extra docker args via GO_DOCKER_ARGS.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd -W 2>/dev/null || pwd)"
export MSYS_NO_PATHCONV=1
exec docker run --rm ${GO_DOCKER_ARGS:-} -v "$ROOT:/src" -v rl-gomod:/go/pkg/mod -v rl-gocache:/root/.cache/go-build \
  -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 -w /src "${GO_IMAGE:-golang:1.27.5-bookworm}" "$@"
