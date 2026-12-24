#!/usr/bin/env bash
# Renders the Helm chart for the cases scripts/ci/test_helm_chart.py asserts on (specification 17.4
# cluster profile: pod disruptions, topology spread, graceful shutdown, load shedding). Helm runs in a
# container pinned by digest. Usage: scripts/ci/helm-render.sh [OUTDIR]   (default target/helm)
# Each case writes OUTDIR/<case>.yaml and OUTDIR/<case>.exit (helm's exit code; the bad-* cases must fail).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && (pwd -W 2>/dev/null || pwd))"
export MSYS_NO_PATHCONV=1
HELM_IMAGE="${HELM_IMAGE:-alpine/helm:3.19.0@sha256:aef9b56f64e866207d9591d0abd8f6d767b36aadd12edf68f8a719716d9d29c9}"
out="${1:-target/helm}"
mkdir -p "$ROOT/$out"

render() {
  local name="$1"; shift
  set +e
  docker run --rm -v "$ROOT:/src" -w /src "$HELM_IMAGE" template t deploy/helm/rolloutlab "$@" > "$ROOT/$out/$name.yaml" 2> "$ROOT/$out/$name.err"
  echo $? > "$ROOT/$out/$name.exit"
  set -e
}

render default
render scaled --set api.replicas=2 --set worker.replicas=3 --set web.replicas=2 \
  --set loadShedding.maxInFlightRequests=128 --set loadShedding.maxQueuedGlobal=150 \
  --set loadShedding.requestBodyTimeoutSeconds=300
render plain --set topologySpread.enabled=false --set gracefulShutdown.preStopSleepSeconds=0 --set web.enabled=false
render metrics --set metrics.enabled=true --set metrics.prometheusRule.enabled=true
render bad-inflight-zero --set loadShedding.maxInFlightRequests=0
render bad-global-text --set loadShedding.maxQueuedGlobal=lots
render bad-global-high --set loadShedding.maxQueuedGlobal=10001
render bad-body-timeout-high --set loadShedding.requestBodyTimeoutSeconds=3601
echo "helm-render: $(find "$ROOT/$out" -maxdepth 1 -name '*.yaml' | wc -l) cases in $out"
