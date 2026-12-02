#!/usr/bin/env bash
# Create the kind cluster, load locally built images and install the chart (lab namespace only).
set -euo pipefail
cd "$(dirname "$0")/../.."
kind create cluster --config deploy/kind/kind-config.yaml
kind load docker-image rolloutlab/rolloutlab:dev rolloutlab/web:dev --name rolloutlab
kubectl create namespace rolloutlab --dry-run=client -o yaml | kubectl apply -f -
kubectl -n rolloutlab create secret generic rolloutlab-metadata --from-literal=DATABASE_URL="${ROLLOUTLAB_DATABASE_URL:?set a PostgreSQL DSN}" --dry-run=client -o yaml | kubectl apply -f -
helm upgrade --install rolloutlab deploy/helm/rolloutlab -n rolloutlab --set operator.enabled=true
