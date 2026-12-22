#!/usr/bin/env bash
# RolloutBench lab level (RL-NFR-05, RL-NFR-06, RL-T-08, RL-T-23): build and pull every image the
# catalogue needs, build the Linux planner, lint each PostgreSQL case with squawk (pinned digest),
# then run every case as a lab campaign (plus replays) inside the pinned Go container with the
# Docker socket, exactly like `just test-lab`. Resumable: per-case results are written to
# benchmarks/results/lab/cases/ after every phase; rerunning skips finished work.
#
# Usage: scripts/bench/lab.sh [harness flags...]     (e.g. -mode dev -case ctl-safe-order/pg17-py)
# Env:   REPLAYS (default 1), SKIP_IMAGES=1 (images already built), CAMPAIGN_TIMEOUT (minutes, default 45)
set -euo pipefail
cd "$(dirname "$0")/../.."
export MSYS_NO_PATHCONV=1
ROOT="$(pwd -W 2>/dev/null || pwd)"
OUT=benchmarks/results/lab
GO_IMAGE="${GO_IMAGE:-golang:1.27.5-bookworm}"
SQUAWK="ghcr.io/sbdchd/squawk:2.75.0@sha256:5c1fddeee26b652888ab773080539962ee39376a40b427be50109d973d167261"
mkdir -p "$OUT/sql" "$OUT/squawk"

gorun() { # go in the pinned container, no Docker socket
  docker run --rm -v "$ROOT:/src" -w /src -v rl-gomod:/go/pkg/mod -v rl-gocache:/root/.cache/go-build \
    -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false "$@"
}

setup_start=$(date +%s)
if [ "${SKIP_IMAGES:-0}" != 1 ]; then
  echo "== images (cold setup)"
  docker build -q -t rolloutlab-example/warehouse-api:v1 examples/warehouse/app/v1
  docker build -q -t rolloutlab-example/warehouse-api:v2 examples/warehouse/app/v2
  for d in app worker; do for v in v1 v2; do
    docker build -q -t "rolloutlab-example/warehouse-go-$( [ $d = app ] && echo api || echo worker ):$v" "examples/warehouse-go/$d/$v"
  done; done
  for v in v1 v2; do
    docker build -q -t "rolloutlab-example/warehouse-go-kafka-worker:$v" "examples/warehouse-go-kafka/worker/$v"
    docker build -q -t "rolloutlab-example/warehouse-nestjs-api:$v" "examples/warehouse-nestjs/app/$v"
    docker build -q -t "rolloutlab-example/warehouse-nestjs-worker:$v" "examples/warehouse-nestjs-worker/worker/$v"
    docker build -q -t "rolloutlab-bench/warehouse-go-mysql-api:$v" "benchmarks/lab/apps/warehouse-go-mysql/app/$v"
  done
  bash benchmarks/oss/build-images.sh
  for img in postgres:16.10-bookworm postgres:17.6-bookworm mysql:8.4.6 rabbitmq:4.0-alpine apache/kafka:3.9.0 \
             redis:7.4-alpine memcached:1.6-alpine "$SQUAWK" "$GO_IMAGE"; do
    docker pull -q "$img" >/dev/null
  done
  RUST_IMAGE="${RUST_IMAGE:-rust:1.100.1-bookworm}" scripts/dev/build-planner.sh bin/linux/rolloutlab-planner
fi
setup_seconds=$(( $(date +%s) - setup_start ))

echo "== manifest and SQL export"
gorun "$GO_IMAGE" sh -c "go run ./cmd/rolloutbench-lab -verify-manifest && go run ./cmd/rolloutbench-lab -export-sql $OUT/sql"

echo "== squawk (static linter arm)"
for f in "$OUT"/sql/*.sql; do
  [ -e "$f" ] || continue
  out="$OUT/squawk/$(basename "${f%.sql}").txt"
  [ -s "$out" ] && continue
  docker run --rm -v "$ROOT/$OUT/sql:/data:ro" "$SQUAWK" --pg-version 17 --assume-in-transaction --reporter gcc \
    "/data/$(basename "$f")" > "$out" 2>&1 || echo "exit $?" >> "$out"
done

echo "== lab campaigns (resumable)"
docker_version=$(docker version --format '{{.Server.Version}}' 2>/dev/null || true)
IFS='|' read -r docker_cpus docker_mem docker_os < <(docker info --format '{{.NCPU}}|{{.MemTotal}}|{{.OperatingSystem}}' 2>/dev/null || echo "||")
# Engine state (CAS, signing key, bundles for replays after a restart) lives in a named volume, on
# a Linux filesystem, so a resumed run can still replay earlier campaigns.
gorun -v /var/run/docker.sock:/var/run/docker.sock -v rl-bench-lab-state:/state \
  -e ROLLOUTLAB_PLANNER=/src/bin/linux/rolloutlab-planner -e ROLLOUTLAB_LABPROXY=/src/bin/linux/rolloutlab-labproxy \
  -e ROLLOUTLAB_BENCH_DOCKER_VERSION="$docker_version" -e ROLLOUTLAB_BENCH_DOCKER_CPUS="$docker_cpus" \
  -e ROLLOUTLAB_BENCH_DOCKER_MEMORY="$docker_mem" -e ROLLOUTLAB_BENCH_DOCKER_OS="$docker_os" \
  -e ROLLOUTLAB_BENCH_SETUP_SECONDS="$setup_seconds" -e ROLLOUTLAB_BENCH_GIT_COMMIT="$(git rev-parse HEAD 2>/dev/null || true)" \
  "$GO_IMAGE" sh -c 'go build -trimpath -o bin/linux/rolloutlab-labproxy ./cmd/labproxy && exec go run ./cmd/rolloutbench-lab -out '"$OUT"' -state /state -replays '"${REPLAYS:-1}"' -campaign-timeout '"${CAMPAIGN_TIMEOUT:-45}"' "$@"' sh "$@"
