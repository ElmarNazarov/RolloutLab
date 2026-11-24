#!/usr/bin/env bash
# Build the Linux planner binary into bin/ (used by Go tests and the container images).
set -euo pipefail
cd "$(dirname "$0")/../.."
mkdir -p bin
scripts/dev/rust.sh sh -c 'cargo build --release -p rolloutlab-planner && cp /target/release/rolloutlab-planner /src/bin/rolloutlab-planner'
