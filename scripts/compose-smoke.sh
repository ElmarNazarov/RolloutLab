#!/usr/bin/env bash
# Compose smoke test of the reference install (RL-NFR-20, RL-T-30): start the compose profile,
# wait for /healthz, check that the control plane really runs on PostgreSQL (not the file
# store) and that the worker reaches the lab runtime, then tear everything down with volumes.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# A separate project name: `down -v` below must never remove the volumes of a real local install.
export COMPOSE_PROJECT_NAME=rolloutlab-smoke
COMPOSE=(docker compose -f "$ROOT/deploy/compose/compose.yaml")

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    "${COMPOSE[@]}" ps >&2 || true
    "${COMPOSE[@]}" logs --no-color --tail 200 rolloutlab metadata >&2 || true
  fi
  "${COMPOSE[@]}" down -v --remove-orphans || true
  exit "$status"
}
trap cleanup EXIT

# Starts the stack, waits for the API and fails unless `doctor --require-lab` passes.
bash "$ROOT/scripts/compose-init.sh"

healthy=""
for _ in $(seq 1 30); do
  if curl -fsS -o /dev/null http://127.0.0.1:8480/healthz; then
    healthy=1
    break
  fi
  sleep 2
done
[ -n "$healthy" ] || { echo "compose smoke: /healthz did not answer" >&2; exit 5; }

doctor="$("${COMPOSE[@]}" exec -T rolloutlab rolloutlab -o json doctor --require-lab)"
echo "$doctor"
# No Python or jq needed on the host: collapse the JSON and match the metadata-store check.
flat="$(printf '%s' "$doctor" | tr -d ' \n\r\t')"
store=""
if printf '%s' "$flat" | grep -q '"name":"metadata-store","ok":true,"detail":"postgres"'; then
  store=postgres
fi
if [ "$store" != "postgres" ]; then
  echo "compose smoke: metadata store is '${store:-missing}', expected postgres (RL-NFR-20)" >&2
  exit 1
fi
echo "compose smoke: ok (metadata store: postgres, lab runtime reachable)"
