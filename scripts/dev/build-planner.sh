#!/usr/bin/env bash
# Build the Linux planner binary (used by Go tests in Linux containers and the container images).
# Usage: build-planner.sh [repo-relative output path, default bin/rolloutlab-planner]
set -euo pipefail
cd "$(dirname "$0")/../.."
OUT="${1:-bin/rolloutlab-planner}"
case "$OUT" in /* | *..*) echo "output must be a repo-relative path" >&2; exit 2 ;; esac
mkdir -p "$(dirname "$OUT")"
scripts/dev/rust.sh sh -c 'cargo build --release --locked -p rolloutlab-planner && cp /target/release/rolloutlab-planner "/src/$1"' sh "$OUT"
