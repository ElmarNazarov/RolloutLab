#!/usr/bin/env bash
# Reference-host series for RL-NFR-02 (planner p95) and RL-NFR-04 (cached lab setup median).
#
# The reference host is 8 vCPU / 32 GiB. This script emulates it on a bigger Docker host: every
# series runs in a container pinned to CPUSET (default 0-7, --cpus=NCPU) with the memory limit at the
# most the Docker VM offers; lab containers are pinned to the same CPUs. It records what the
# containers see, writes the raw samples and the statistics to benchmarks/results/reference-host.json
# and renders docs/benchmarks/reference-host.md from that JSON (scripts/bench/benchstats.py).
#
# Usage: scripts/bench/reference-host.sh [planner|lab|all]   (default: all)
#   planner  NFR-02: PROCS fresh processes (default 20) x 20 plan() calls of the reference model;
#            the first call of each process is the cold sample. Needs no Docker socket.
#   lab      NFR-04: LAB_RUNS lab setups (default 20) of examples/warehouse through the real lab
#            launcher, request to ready. Mounts the Docker socket; builds the example images first.
# A series that is not run keeps its previous section in the JSON (or stays "pending").
# Overrides: CPUSET, NCPU, PROCS, LAB_RUNS, RUST_IMAGE, GO_IMAGE, PY_IMAGE.
set -euo pipefail
MODE="${1:-all}"
case "$MODE" in planner | lab | all) ;; *) echo "usage: $0 [planner|lab|all]" >&2; exit 2 ;; esac
REPO="$(cd "$(dirname "$0")/../.." && pwd)"
ROOT="$(cd "$REPO" && pwd -W 2>/dev/null || pwd)" # Docker mount path (Windows form under Git Bash)
export MSYS_NO_PATHCONV=1
CPUSET="${CPUSET:-0-7}"
NCPU="${NCPU:-8}"
PROCS="${PROCS:-20}"
LAB_RUNS="${LAB_RUNS:-20}"
RUST_IMAGE="${RUST_IMAGE:-rust:1.100.1-bookworm}"
GO_IMAGE="${GO_IMAGE:-golang:1.27.5-bookworm}"
PY_IMAGE="${PY_IMAGE:-python:3.13-slim}"
TMP="$REPO/.rolloutlab/bench" # gitignored scratch for raw per-run files
OUT_JSON=benchmarks/results/reference-host.json
OUT_MD=docs/benchmarks/reference-host.md

MEM="$(docker info --format '{{.MemTotal}}')"
PIN=(--cpuset-cpus="$CPUSET" --cpus="$NCPU" --memory="${MEM}b" --memory-swap="${MEM}b")
mkdir -p "$TMP"
{
  echo "requested_cpuset=$CPUSET"
  echo "requested_cpus=$NCPU"
  echo "requested_memory_bytes=$MEM"
  echo "docker_version=$(docker version --format '{{.Server.Version}}')"
  echo "docker_vm_ncpu=$(docker info --format '{{.NCPU}}')"
  echo "docker_vm_mem_total_bytes=$MEM"
  echo "docker_vm_kernel=$(docker info --format '{{.KernelVersion}}')"
  echo "docker_os=$(docker info --format '{{.OperatingSystem}}')"
  echo "host_os=$(uname -s)"
} > "$TMP/host-hw.txt"

report_args=()
status=0
started=$(date +%s)

if [ "$MODE" = planner ] || [ "$MODE" = all ]; then
  rm -rf "$TMP/planner" && mkdir -p "$TMP/planner"
  echo "== RL-NFR-02 planner series: $PROCS processes, CPUs $CPUSET, memory $MEM bytes" >&2
  docker run --rm "${PIN[@]}" -v "$ROOT:/src" -v rl-cargo:/usr/local/cargo/registry -v rl-target:/target \
    -e CARGO_TARGET_DIR=/target -e CARGO_TERM_COLOR=never -e PROCS="$PROCS" -w /src "$RUST_IMAGE" sh -c '
      set -e
      cargo test --release --locked -q -p rolloutlab-planner --test nfr02_bench --no-run
      sh scripts/bench/hw-probe.sh > .rolloutlab/bench/planner-hw.txt
      i=1
      while [ "$i" -le "$PROCS" ]; do
        n=$(printf %02d "$i")
        ROLLOUTLAB_NFR02_SAMPLES=/src/.rolloutlab/bench/planner/proc-$n.json \
          cargo test --release --locked -q -p rolloutlab-planner --test nfr02_bench -- --ignored --exact nfr02_planner_p95 --nocapture
        i=$((i + 1))
      done'
  report_args+=(--planner-procs .rolloutlab/bench/planner --planner-hw .rolloutlab/bench/planner-hw.txt)
fi

if [ "$MODE" = lab ] || [ "$MODE" = all ]; then
  echo "== RL-NFR-04 lab series: $LAB_RUNS setups of examples/warehouse, CPUs $CPUSET" >&2
  # The images the warehouse example declares, cached before timing (a cached lab setup).
  docker build -q -t rolloutlab-example/warehouse-api:v1 "$ROOT/examples/warehouse/app/v1" >/dev/null
  docker build -q -t rolloutlab-example/warehouse-api:v2 "$ROOT/examples/warehouse/app/v2" >/dev/null
  docker pull -q postgres:17.6-bookworm >/dev/null
  rm -f "$TMP/lab-setup.json"
  docker run --rm "${PIN[@]}" -v /var/run/docker.sock:/var/run/docker.sock -v "$ROOT:/src" -w /src \
    -v rl-gomod:/go/pkg/mod -v rl-gocache:/root/.cache/go-build \
    -e ROLLOUTLAB_LABPROXY=/src/bin/linux/rolloutlab-labproxy -e ROLLOUTLAB_TEST_DOCKER=1 \
    -e ROLLOUTLAB_NFR04_OUT=/src/.rolloutlab/bench/lab-setup.json -e ROLLOUTLAB_NFR04_RUNS="$LAB_RUNS" \
    -e ROLLOUTLAB_LAB_CPUSET="$CPUSET" -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false "$GO_IMAGE" sh -c '
      set -e
      sh scripts/bench/hw-probe.sh > .rolloutlab/bench/lab-hw.txt
      go build -trimpath -o bin/linux/rolloutlab-labproxy ./cmd/labproxy
      go test -count=1 -v -timeout 90m -run "^TestReferenceLabSetupSeries$" ./internal/rehearsal/' || status=$?
  if [ -f "$TMP/lab-setup.json" ]; then
    # Failed setups are in the file and make the section INCONCLUSIVE; they are never dropped.
    report_args+=(--lab .rolloutlab/bench/lab-setup.json --lab-hw .rolloutlab/bench/lab-hw.txt)
  else
    echo "lab series wrote no result (skipped or failed before the first setup); lab section unchanged" >&2
    if [ "$status" -eq 0 ]; then status=1; fi
  fi
fi

if [ ${#report_args[@]} -gt 0 ]; then
  docker run --rm -v "$ROOT:/src" -w /src "$PY_IMAGE" python3 -I scripts/bench/benchstats.py report \
    "${report_args[@]}" --host-hw .rolloutlab/bench/host-hw.txt \
    --generated-at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --json-out "$OUT_JSON" --md-out "$OUT_MD"
  echo "wrote $OUT_JSON and $OUT_MD in $(($(date +%s) - started)) s" >&2
fi
exit "$status"
