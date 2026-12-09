#!/usr/bin/env bash
# Create the kind cluster, load locally built images and install the chart (lab namespace only).
#
# The RehearsalRun operator needs a project service token (read,start) from the running API, so it
# is installed only when ROLLOUTLAB_OPERATOR_TOKEN is set: run this script once, create a project
# and a token (POST /v1/projects/{p}/tokens, docs/guides/ci-integration.md), then run it again with
# ROLLOUTLAB_OPERATOR_TOKEN=<token>.
set -euo pipefail
cd "$(dirname "$0")/../.."
grep -qx rolloutlab <<<"$(kind get clusters 2>/dev/null)" || kind create cluster --config deploy/kind/kind-config.yaml
kind load docker-image rolloutlab/rolloutlab:dev rolloutlab/web:dev --name rolloutlab
kubectl create namespace rolloutlab --dry-run=client -o yaml | kubectl apply -f -
kubectl -n rolloutlab create secret generic rolloutlab-metadata --from-literal=DATABASE_URL="${ROLLOUTLAB_DATABASE_URL:?set a PostgreSQL DSN}" --dry-run=client -o yaml | kubectl apply -f -
operator=false
if [ -n "${ROLLOUTLAB_OPERATOR_TOKEN:-}" ]; then
  kubectl -n rolloutlab create secret generic rolloutlab-operator-token --from-literal=token="$ROLLOUTLAB_OPERATOR_TOKEN" --dry-run=client -o yaml | kubectl apply -f -
  operator=true
else
  echo "ROLLOUTLAB_OPERATOR_TOKEN not set: installing without the RehearsalRun operator" >&2
fi
helm upgrade --install rolloutlab deploy/helm/rolloutlab -n rolloutlab --set operator.enabled=$operator
