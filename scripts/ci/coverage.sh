#!/usr/bin/env bash
# RL-NFR-17: coverage measurement and floor for the critical control logic (planner side, policy,
# campaign state machine, oracle, recovery/rehearsal, domain).
#
# HONEST SCOPE: Go's coverage tool measures STATEMENT coverage, not branch coverage. The numbers
# printed here are statement coverage of each package by its own tests (Docker lab tests skipped
# unless ROLLOUTLAB_TEST_DOCKER=1). The requirement asks for >= 85 % branch-aware coverage; the
# floors in coverage-thresholds.txt are the currently met statement-coverage levels (ratchet: raise,
# never lower). Branch coverage of every language is measured by scripts/ci/branch-coverage.sh.
#
# Rust: when cargo-llvm-cov is installed, the planner crates are measured too (line coverage on
# stable; branch coverage is in branch-coverage.sh on a pinned nightly). RUST_MIN_LINES sets the floor.
#
# Usage: bash scripts/ci/coverage.sh            (Go, inside the Go toolchain; see scripts/dev/go.sh)
#        COVERAGE_RUST=1 bash scripts/ci/coverage.sh   (Rust only)
set -euo pipefail
cd "$(dirname "$0")/../.."
THRESHOLDS="${COVERAGE_THRESHOLDS:-scripts/ci/coverage-thresholds.txt}"
OUT="${COVERAGE_OUT:-coverage}"
TARGET=85
mkdir -p "$OUT"
fail=0

if [[ "${COVERAGE_RUST:-0}" == "1" ]]; then
  if ! command -v cargo-llvm-cov >/dev/null 2>&1 && ! cargo llvm-cov --version >/dev/null 2>&1; then
    echo "cargo-llvm-cov not installed: Rust coverage NOT measured"
    exit 1
  fi
  min="${RUST_MIN_LINES:-0}"
  echo "Rust planner crates: LINE coverage (not branch coverage), floor ${min}%, target ${TARGET}% branch-aware"
  # The CLI entry points (src/bin/: planner main, rolloutbench harness) are excluded: they are thin
  # argv/IO wrappers exercised by the Go contract tests and the bench job, not by cargo tests.
  cargo llvm-cov --workspace --locked --summary-only --ignore-filename-regex 'src/bin/' \
    --fail-under-lines "$min" | tee "$OUT/rust-summary.txt"
  exit 0
fi

echo "RL-NFR-17 Go coverage: STATEMENT coverage (Go does not measure branch coverage); target ${TARGET}% branch-aware"
printf '%-24s %8s %8s %s\n' package stmt% floor status
while read -r pkg min; do
  [[ -z "${pkg}" || "${pkg}" == \#* ]] && continue
  name="$(echo "$pkg" | tr '/.' '__')"
  if ! go test -count=1 -covermode=atomic -coverprofile="$OUT/$name.out" "./$pkg/" >"$OUT/$name.log" 2>&1; then
    cat "$OUT/$name.log"
    printf '%-24s %8s %8s %s\n' "$pkg" "-" "$min" "TESTS FAILED"
    fail=1
    continue
  fi
  pct="$(go tool cover -func="$OUT/$name.out" | awk '/^total:/ {sub("%","",$3); print $3}')"
  status="ok"
  if awk -v p="$pct" -v m="$min" 'BEGIN{exit !(p+0 < m+0)}'; then
    status="BELOW FLOOR"
    fail=1
  elif awk -v p="$pct" -v t="$TARGET" 'BEGIN{exit !(p+0 < t+0)}'; then
    status="ok (below ${TARGET}% target)"
  fi
  printf '%-24s %8s %8s %s\n' "$pkg" "$pct" "$min" "$status"
done <"$THRESHOLDS"
exit "$fail"
