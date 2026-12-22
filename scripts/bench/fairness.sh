#!/usr/bin/env bash
# RL-NFR-08 fairness and overload benchmark on the Compose reference install (PostgreSQL metadata,
# in-process worker). It starts the stack under its own project name, writes one registry per
# fairness project (scripts/bench/fairness-registries.sh), runs benchmarks/load/fairness.js with the
# pinned k6 image on the stack's control network, snapshots /metrics, writes
# benchmarks/results/fairness.json (per-project queue waits, Jain's fairness index, overload 429s)
# and benchmarks/results/fairness-metrics.prom, then removes the stack with its volumes.
#
# Needs: docker with compose v2.20+, a Docker socket for the worker (compose-init.sh), curl.
# Env: ROLLOUTLAB_FAIRNESS_KEEP=1 keeps the stack; ROLLOUTLAB_FAIRNESS_OUT (default
# benchmarks/results/fairness.json); PROJECTS, CAMPAIGNS, BURST pass through to the script;
# ROLLOUTLAB_MAX_QUEUED_PER_PROJECT sets the backlog limit (default 20).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
K6_IMAGE=grafana/k6:2.4.0@sha256:d41bb79cd8de5a7ad619b53570e3712633e8bff0937010a5c6c57a4747e7a276
# busybox wget of the pinned Prometheus image reads /metrics on the control network.
PROM_IMAGE=prom/prometheus:v3.17.0@sha256:a6f2ddb4d32d78318cb4b13444db5bc15121785be19b74599ae1067a9a20761c
# A separate project name: `down -v` below must never remove the volumes of a real local install.
export COMPOSE_PROJECT_NAME="${ROLLOUTLAB_FAIRNESS_PROJECT:-rolloutlab-fairness}"
case "$COMPOSE_PROJECT_NAME" in rolloutlab) echo "fairness: refusing to run against the default project name" >&2; exit 2 ;; esac
COMPOSE=(docker compose -f "$ROOT/deploy/compose/compose.yaml")
NET="${COMPOSE_PROJECT_NAME}_control"
OUT="${ROLLOUTLAB_FAIRNESS_OUT:-benchmarks/results/fairness.json}"
REG="$ROOT/deploy/compose/registries/fairness"
RUN_ID="compose-$(date -u +%Y%m%dT%H%M%SZ)"
WORK="$(mktemp -d)"
# Docker Desktop on Windows cannot mount a Git Bash /tmp path; hand it the Windows form.
WORK_MOUNT="$WORK"
if command -v cygpath >/dev/null 2>&1; then WORK_MOUNT="$(cygpath -m "$WORK")"; fi
export MSYS_NO_PATHCONV=1

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    "${COMPOSE[@]}" logs --no-color --tail 200 rolloutlab >&2 || true
  fi
  if [ "${ROLLOUTLAB_FAIRNESS_KEEP:-0}" != 1 ]; then
    "${COMPOSE[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
    rm -rf "$REG"
  fi
  rm -rf "$WORK"
  exit "$status"
}
trap cleanup EXIT

echo "== registries"
bash scripts/bench/fairness-registries.sh "$REG" "${PROJECTS:-4}" >/dev/null

echo "== compose stack ($COMPOSE_PROJECT_NAME)"
bash scripts/compose-init.sh
for _ in $(seq 1 60); do
  curl -fsS http://127.0.0.1:8480/healthz >/dev/null && break
  sleep 2
done
curl -fsS http://127.0.0.1:8480/healthz >/dev/null || { echo "fairness: /healthz did not answer" >&2; exit 5; }
TOKEN="$("${COMPOSE[@]}" exec -T rolloutlab cat /var/lib/rolloutlab/bootstrap-token | tr -d '\r\n')"
[ -n "$TOKEN" ] || { echo "fairness: no bootstrap token" >&2; exit 5; }

HOST="$(uname -srm); $(getconf _NPROCESSORS_ONLN 2>/dev/null || echo '?') CPUs; $(awk '/MemTotal/ {printf "%.1f GiB", $2/1048576}' /proc/meminfo 2>/dev/null || echo 'memory ?')"
PROFILE="compose reference install (PostgreSQL metadata, one in-process worker, model-mode campaigns); host: $HOST"

echo "== k6 ($RUN_ID)"
chmod 777 "$WORK"
set +e
docker run --rm --network "$NET" -v "$ROOT/benchmarks:/bench:ro" -v "$WORK_MOUNT:/out" \
  -e BASE_URL=http://rolloutlab:8480 -e TOKEN="$TOKEN" -e RUN_ID="$RUN_ID" -e PROFILE="$PROFILE" \
  -e REGISTRY_ROOT=/registries/fairness -e OUT=/out/fairness.json \
  -e PROJECTS="${PROJECTS:-4}" -e CAMPAIGNS="${CAMPAIGNS:-20}" -e BURST="${BURST:-30}" \
  "$K6_IMAGE" run --quiet /bench/load/fairness.js
rc=$?
set -e

echo "== metrics snapshot"
docker run --rm --network "$NET" --entrypoint wget "$PROM_IMAGE" -qO- http://rolloutlab:9480/metrics >"$WORK/metrics.prom" || true

[ -s "$WORK/fairness.json" ] || { echo "fairness: k6 wrote no result (exit $rc)" >&2; exit 1; }
mkdir -p "$(dirname "$OUT")"
cp "$WORK/fairness.json" "$OUT"
[ -s "$WORK/metrics.prom" ] && cp "$WORK/metrics.prom" "$(dirname "$OUT")/fairness-metrics.prom"
echo "fairness: wrote $OUT (k6 exit $rc)"
exit "$rc"
