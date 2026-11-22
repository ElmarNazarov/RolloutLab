#!/usr/bin/env bash
# Run a cargo command inside the pinned Rust toolchain container (the container route is
# the reference dev path and needs no native toolchain).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd -W 2>/dev/null || pwd)"
export MSYS_NO_PATHCONV=1
exec docker run --rm -v "$ROOT:/src" -v rl-cargo:/usr/local/cargo/registry -v rl-target:/target \
  -e CARGO_TARGET_DIR=/target -e CARGO_TERM_COLOR=never -w /src "${RUST_IMAGE:-rolloutlab/rust-dev:1.100.1}" "$@"
