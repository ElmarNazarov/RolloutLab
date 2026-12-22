#!/usr/bin/env bash
# RL-NFR-17: BRANCH coverage measurement for every language, against ratcheted floors in
# scripts/ci/branch-coverage-thresholds.txt (raise, never lower; target 85 % branch-aware).
#
# Tools (all pinned):
#   go      gobco v1.3.4 -branch (go install of a fixed module version whose module hash is checked
#           against GOBCO_SUM first; the Go checksum database verifies the download too): each
#           branch of every if/for/switch/&&/|| must be taken both ways. Docker lab tests are
#           skipped (ROLLOUTLAB_TEST_DOCKER unset), as in coverage.sh.
#   rust    cargo-llvm-cov 0.9.4 --branch on the pinned toolchain nightly-2026-12-15 (branch coverage
#           is unstable in rustc); src/bin/ entry points excluded as in coverage.sh.
#   python  coverage.py 7.18.0 --branch: covered / total branch destinations.
#   ts      @vitest/coverage-v8 4.1.12 (pinned in each package.json/package-lock.json): V8 branches.
#
# Usage: bash scripts/ci/branch-coverage.sh go               (inside the Go toolchain, scripts/dev/go.sh)
#        bash scripts/ci/branch-coverage.sh rust             (nightly + cargo-llvm-cov installed)
#        bash scripts/ci/branch-coverage.sh python ai        (deps of the package installed)
#        bash scripts/ci/branch-coverage.sh ts sdk/typescript (npm ci done in the package)
# Prints "lang target branch% floor status" and exits non-zero when a target is below its floor.
set -euo pipefail
cd "$(dirname "$0")/../.."
ROOT="$(pwd)"
THRESHOLDS="${BRANCH_THRESHOLDS:-scripts/ci/branch-coverage-thresholds.txt}"
OUT="${COVERAGE_OUT:-$ROOT/coverage}"
GOBCO_VERSION="${GOBCO_VERSION:-v1.3.4}"
GOBCO_SUM="${GOBCO_SUM:-h1:4weHt9u2CyTOnEJ/7z6fAcHZvJHy1pNXm8danDh3TA8=}" # tag v1.3.4 = commit 4c9ea04b
RUST_NIGHTLY="${RUST_NIGHTLY:-nightly-2026-12-15}"
LLVM_COV_VERSION="${LLVM_COV_VERSION:-0.9.4}"
COVERAGE_PY_VERSION="${COVERAGE_PY_VERSION:-7.18.0}"
TARGET=85
lang="${1:?usage: branch-coverage.sh go|rust|python DIR|ts DIR}"
only="${2:-}"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"
fail=0

floor_of() { awk -v l="$1" -v t="$2" '$1 == l && $2 == t {print $3}' "$THRESHOLDS"; }

report() { # lang target covered total
  local pct floor status
  pct="$(awk -v c="$3" -v n="$4" 'BEGIN{ if (n+0 == 0) print "0.00"; else printf "%.2f", 100*c/n }')"
  floor="$(floor_of "$1" "$2")"
  status="ok"
  if [[ -z "$floor" ]]; then
    status="NO FLOOR"; fail=1
  elif awk -v p="$pct" -v m="$floor" 'BEGIN{exit !(p+0 < m+0)}'; then
    status="BELOW FLOOR"; fail=1
  elif awk -v p="$pct" -v t="$TARGET" 'BEGIN{exit !(p+0 < t+0)}'; then
    status="ok (below ${TARGET}% target)"
  fi
  printf '%-7s %-22s %8s %9s %6s %s\n' "$1" "$2" "$pct" "$3/$4" "${floor:--}" "$status"
}

echo "RL-NFR-17 BRANCH coverage ($lang); target ${TARGET}% branch-aware"
printf '%-7s %-22s %8s %9s %6s %s\n' lang target branch% taken floor status
case "$lang" in
go)
  sum="$(go mod download -json "github.com/rillig/gobco@${GOBCO_VERSION}" | sed -n 's/.*"Sum": "\(.*\)".*/\1/p')"
  if [[ "$sum" != "$GOBCO_SUM" ]]; then
    echo "gobco ${GOBCO_VERSION} module hash $sum does not match the pinned $GOBCO_SUM"
    exit 1
  fi
  pkgs=()
  while read -r l pkg _; do
    [[ "$l" != "go" ]] && continue
    [[ -n "$only" && "$pkg" != "$only" ]] && continue
    pkgs+=("$pkg")
  done < <(grep -v '^#' "$THRESHOLDS")
  GOBIN="$OUT" go install "github.com/rillig/gobco@${GOBCO_VERSION}"
  # gobco type-checks each package from source (minutes per package), so GOBCO_JOBS packages run
  # in parallel; each works on its own temporary copy of the module.
  jobs_max="${GOBCO_JOBS:-3}"
  for pkg in "${pkgs[@]}"; do
    name="$(echo "$pkg" | tr '/.' '__')"
    rm -f "$OUT/gobco-$name.rc"
    while (( $(jobs -rp | wc -l) >= jobs_max )); do wait -n || true; done
    ( "$OUT/gobco" -branch "./$pkg/" >"$OUT/gobco-$name.txt" 2>&1; echo $? >"$OUT/gobco-$name.rc" ) &
  done
  wait
  for pkg in "${pkgs[@]}"; do
    name="$(echo "$pkg" | tr '/.' '__')"
    if [[ "$(cat "$OUT/gobco-$name.rc" 2>/dev/null)" != "0" ]] || ! grep -q '^Branch coverage: ' "$OUT/gobco-$name.txt"; then
      cat "$OUT/gobco-$name.txt"
      printf '%-7s %-22s %8s %9s %6s %s\n' go "$pkg" - - "$(floor_of go "$pkg")" "TESTS FAILED"
      fail=1
      continue
    fi
    read -r c n < <(sed -n 's/^Branch coverage: \([0-9]*\)\/\([0-9]*\).*/\1 \2/p' "$OUT/gobco-$name.txt")
    report go "$pkg" "$c" "$n"
  done
  ;;
rust)
  cargo "+$RUST_NIGHTLY" llvm-cov --workspace --locked --branch --summary-only --ignore-filename-regex 'src/bin/' \
    | tee "$OUT/rust-branch-summary.txt"
  # TOTAL row: ... Branches MissedBranches Cover (last three columns).
  read -r n m < <(awk '$1 == "TOTAL" {print $(NF-2), $(NF-1)}' "$OUT/rust-branch-summary.txt")
  report rust crates "$((n - m))" "$n"
  ;;
python)
  dir="${only:?python needs the package directory}"
  name="$(echo "$dir" | tr '/.' '__')"
  export COVERAGE_FILE="$OUT/python-$name.coverage"
  if ! ( cd "$dir" && python -m coverage run --branch --source=src -m pytest -q -p no:cacheprovider >"$OUT/python-$name.log" 2>&1 &&
         python -m coverage json -q -o "$OUT/python-branch.json" ); then
    cat "$OUT/python-$name.log"; echo "python $dir: TESTS FAILED"; exit 1
  fi
  read -r c n < <(python -c 'import json,sys; t=json.load(open(sys.argv[1]))["totals"]; print(t["covered_branches"], t["num_branches"])' "$OUT/python-branch.json")
  report python "$dir" "$c" "$n"
  ;;
ts)
  dir="${only:?ts needs the package directory}"
  case "$dir" in
    sdk/typescript) include=(--coverage.include='src/**') ;;
    apps/web) include=(--coverage.include='app/**' --coverage.include='components/**' --coverage.include='lib/**') ;;
    *) echo "unknown TypeScript package $dir"; exit 2 ;;
  esac
  rep="$OUT/ts-$(echo "$dir" | tr '/.' '__')"
  if ! ( cd "$dir" && npx vitest run --coverage.enabled --coverage.provider=v8 "${include[@]}" \
      --coverage.reporter=json-summary --coverage.reportsDirectory="$rep" >"$rep.log" 2>&1 ); then
    cat "$rep.log"; echo "ts $dir: TESTS FAILED"; exit 1
  fi
  read -r c n < <(node -e 'const b=require(process.argv[1]).total.branches; console.log(b.covered, b.total)' "$rep/coverage-summary.json")
  report ts "$dir" "$c" "$n"
  ;;
*)
  echo "unknown language $lang"; exit 2 ;;
esac
exit "$fail"
