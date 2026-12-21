#!/usr/bin/env bash
# Kind end-to-end run of the Kubernetes profile (RL-FR-35, RL-T-29). It creates a disposable kind
# cluster from deploy/kind/kind-config.yaml, loads locally built images, runs the kind admission
# and lab tests (internal/lab/kind_test.go) against the real API server, installs the Helm chart
# with worker.labMode=kube, a TLS secret and the RehearsalRun operator, checks that the OIDC egress
# policy is admitted by the API server, rehearses the warehouse example through the worker pod's
# kube lab runner and fails unless the verdict is TESTED_PASS. The cluster is deleted at the end
# (ROLLOUTLAB_KIND_KEEP=1 keeps it). Nothing here talks to a non-kind cluster: the kubeconfig is a
# private file written by kind for this cluster only.
#
# Needs: docker, kind, kubectl, helm, jq, openssl, curl; go (or docker for a golang container).
# Optional: ROLLOUTLAB_KIND_CLUSTER (default rolloutlab-e2e), ROLLOUTLAB_KIND_SKIP_BUILD=1.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
CLUSTER="${ROLLOUTLAB_KIND_CLUSTER:-rolloutlab-e2e}"
case "$CLUSTER" in rolloutlab|rolloutlab-*) ;; *) echo "kind-e2e: cluster name must be rolloutlab[-name]" >&2; exit 2 ;; esac
CTX="kind-$CLUSTER"
NS=rolloutlab
WORK="$(mktemp -d)"
export KUBECONFIG="$WORK/kubeconfig"
GO_IMAGE="${GO_IMAGE:-golang:1.27.5-bookworm}"
PG_IMAGE=postgres:17.6-bookworm
FLYWAY_IMAGE=flyway/flyway:11.14.1

for tool in docker kind kubectl helm jq openssl curl; do
  command -v "$tool" >/dev/null || { echo "kind-e2e: $tool is required" >&2; exit 2; }
done

pf_pid=""
watch_pid=""
cleanup() {
  status=$?
  [ -n "$pf_pid" ] && kill "$pf_pid" 2>/dev/null || true
  [ -n "$watch_pid" ] && kill "$watch_pid" 2>/dev/null || true
  if [ "$status" -ne 0 ] && [ -f "$KUBECONFIG" ]; then
    kubectl get pods -A -o wide >&2 || true
    kubectl get ns -l io.rolloutlab.lab >&2 || true
    kubectl -n "$NS" logs deploy/rolloutlab-worker --tail 200 >&2 || true
    kubectl -n "$NS" logs deploy/rolloutlab-api --tail 20 >&2 || true
    kubectl get events -A --sort-by=.lastTimestamp 2>/dev/null | tail -n 60 >&2 || true
    kubectl describe node "$CLUSTER-worker" 2>/dev/null | sed -n '/Allocated resources/,/Events/p' >&2 || true
  fi
  if [ "${ROLLOUTLAB_KIND_KEEP:-0}" != 1 ]; then
    kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
  fi
  rm -rf "$WORK"
  exit "$status"
}
trap cleanup EXIT

step() { echo "== $*"; }

step "kind cluster $CLUSTER"
kind create cluster --name "$CLUSTER" --config deploy/kind/kind-config.yaml --kubeconfig "$KUBECONFIG" --wait 120s
kubectl config use-context "$CTX" >/dev/null

if [ "${ROLLOUTLAB_KIND_SKIP_BUILD:-0}" != 1 ]; then
  step "build images"
  docker build -q -f deploy/docker/Dockerfile -t rolloutlab/rolloutlab:dev .
  docker build -q -t rolloutlab-example/warehouse-api:v1 examples/warehouse/app/v1
  docker build -q -t rolloutlab-example/warehouse-api:v2 examples/warehouse/app/v2
fi
# A pulled multi-platform image keeps an index whose other platforms have no local content, which
# kind's "ctr images import --all-platforms" refuses ("content digest ... not found"). Rebuilding it
# FROM itself yields a single-platform image under the same name, like the locally built images.
for img in "$PG_IMAGE" "$FLYWAY_IMAGE"; do
  docker pull -q "$img"
  printf 'FROM %s\n' "$img" | docker build -q -t "$img" - >/dev/null
done
step "load images"
kind load docker-image --name "$CLUSTER" rolloutlab/rolloutlab:dev rolloutlab-example/warehouse-api:v1 rolloutlab-example/warehouse-api:v2 "$PG_IMAGE" "$FLYWAY_IMAGE"

# Pins come from the lab node's own image store: the kube lab runs images by content ID only
# (imagePullPolicy Never), so the pinned ID is exactly what the node starts.
LAB_NODE="$CLUSTER-worker"
pin() { docker exec "$LAB_NODE" crictl inspecti -o json "$1" | jq -er .status.id; }
PIN_PG="$(pin docker.io/library/$PG_IMAGE)"
PIN_FW="$(pin docker.io/$FLYWAY_IMAGE)"
PIN_V1="$(pin docker.io/rolloutlab-example/warehouse-api:v1)"
PIN_V2="$(pin docker.io/rolloutlab-example/warehouse-api:v2)"

step "kind admission and lab tests (internal/lab/kind_test.go)"
test_env=(ROLLOUTLAB_TEST_KIND=1 ROLLOUTLAB_KIND_CONTEXT="$CTX" ROLLOUTLAB_KIND_POSTGRES_IMAGE="$PIN_PG" ROLLOUTLAB_KIND_FLYWAY_IMAGE="$PIN_FW" CGO_ENABLED=0)
if command -v go >/dev/null; then
  env "${test_env[@]}" go test -count=1 -v -run 'TestKind' ./internal/lab/
else
  MSYS_NO_PATHCONV=1 docker run --rm --network host -v "$ROOT:/src" -v "$KUBECONFIG:/kubeconfig:ro" -w /src \
    -e KUBECONFIG=/kubeconfig $(printf -- '-e %s ' "${test_env[@]}") "$GO_IMAGE" go test -count=1 -v -run 'TestKind' ./internal/lab/
fi

step "metadata database and secrets"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "$NS" apply -f - <<EOF
apiVersion: apps/v1
kind: Deployment
metadata: {name: metadata-db}
spec:
  selector: {matchLabels: {app: metadata-db}}
  template:
    metadata: {labels: {app: metadata-db}}
    spec:
      containers:
        - name: postgres
          image: $PG_IMAGE
          imagePullPolicy: Never
          env: [{name: POSTGRES_PASSWORD, value: e2e-only}, {name: POSTGRES_DB, value: rolloutlab}]
          readinessProbe: {exec: {command: [pg_isready, -U, postgres]}, periodSeconds: 2}
---
apiVersion: v1
kind: Service
metadata: {name: metadata-db}
spec: {selector: {app: metadata-db}, ports: [{port: 5432}]}
EOF
kubectl -n "$NS" rollout status deploy/metadata-db --timeout 180s
kubectl -n "$NS" create secret generic rolloutlab-metadata \
  --from-literal=DATABASE_URL="postgres://postgres:e2e-only@metadata-db:5432/rolloutlab?sslmode=disable" --dry-run=client -o yaml | kubectl apply -f -
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=rolloutlab-api -addext subjectAltName=DNS:rolloutlab-api \
  -keyout "$WORK/tls.key" -out "$WORK/tls.crt" 2>/dev/null
kubectl -n "$NS" create secret tls rolloutlab-tls --cert "$WORK/tls.crt" --key "$WORK/tls.key" --dry-run=client -o yaml | kubectl apply -f -

API_IPS="$(kubectl get endpointslices -n default -l kubernetes.io/service-name=kubernetes -o jsonpath='{.items[*].endpoints[*].addresses[*]}')"
[ -n "$API_IPS" ] || { echo "kind-e2e: no API server endpoints" >&2; exit 1; }
{
  echo "image: {repository: rolloutlab/rolloutlab, tag: dev, pullPolicy: Never}"
  echo "web: {enabled: false}"
  echo "api:"
  echo "  tls: {secretName: rolloutlab-tls, caKey: tls.crt}"
  echo "worker:"
  echo "  labMode: kube"
  echo "  kube:"
  echo "    labNodeSelector: {rolloutlab.io/lab: \"true\"}"
  echo "    apiServerCIDRs:"
  for ip in $API_IPS; do echo "      - $ip/32"; done
} >"$WORK/values.yaml"

step "OIDC egress policy is admitted by the API server (server-side dry run)"
helm template rolloutlab deploy/helm/rolloutlab -n "$NS" -f "$WORK/values.yaml" \
  --set api.oidc.issuer=https://idp.example.test --set 'api.oidc.egressCIDRs={192.0.2.0/24}' \
  --show-only templates/control-plane.yaml | kubectl -n "$NS" apply --dry-run=server -f - >/dev/null
helm template rolloutlab deploy/helm/rolloutlab -n "$NS" -f "$WORK/values.yaml" \
  --set api.oidc.issuer=https://idp.example.test --set 'api.oidc.egressCIDRs={192.0.2.0/24}' \
  --show-only templates/control-plane.yaml | grep -q "name: rolloutlab-api-oidc-egress"

step "install the chart (worker.labMode=kube, TLS)"
helm upgrade --install rolloutlab deploy/helm/rolloutlab -n "$NS" -f "$WORK/values.yaml" --wait --timeout 6m
kubectl -n "$NS" rollout status deploy/rolloutlab-api --timeout 180s
kubectl -n "$NS" rollout status deploy/rolloutlab-worker --timeout 180s

step "lab runner admission policy refuses a namespace outside rl-*"
if kubectl --as "system:serviceaccount:$NS:rolloutlab-worker" create namespace not-a-lab 2>"$WORK/deny.txt"; then
  echo "kind-e2e: the worker account created a non-lab namespace" >&2; exit 1
fi
cat "$WORK/deny.txt"

step "doctor --require-lab in the worker pod"
kubectl -n "$NS" exec deploy/rolloutlab-worker -- rolloutlab -o json doctor --require-lab | tee "$WORK/doctor.json"
jq -e '.. | objects | select(.name? == "lab-runtime") | select(.ok == true)' "$WORK/doctor.json" >/dev/null

step "operator with a project service token"
kubectl -n "$NS" port-forward svc/rolloutlab-api 18480:8480 >/dev/null 2>&1 &
pf_pid=$!
for _ in $(seq 1 30); do curl -fsS --cacert "$WORK/tls.crt" --resolve rolloutlab-api:18480:127.0.0.1 https://rolloutlab-api:18480/healthz >/dev/null 2>&1 && break; sleep 1; done
BOOT="$(kubectl -n "$NS" exec deploy/rolloutlab-api -- cat /var/lib/rolloutlab/bootstrap-token)"
api() { curl -fsS --cacert "$WORK/tls.crt" --resolve rolloutlab-api:18480:127.0.0.1 -H "Authorization: Bearer $BOOT" -H 'Content-Type: application/json' "$@"; }
api -X POST https://rolloutlab-api:18480/v1/projects -d '{"id":"kind-e2e","name":"kind e2e","registryPath":"/registries/kind-e2e"}' >/dev/null
OPTOKEN="$(api -X POST https://rolloutlab-api:18480/v1/projects/kind-e2e/tokens -d '{"name":"operator","scopes":["read","start"],"ttlSeconds":3600}' | jq -er .token)"
kubectl -n "$NS" create secret generic rolloutlab-operator-token --from-literal=token="$OPTOKEN" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
helm upgrade --install rolloutlab deploy/helm/rolloutlab -n "$NS" -f "$WORK/values.yaml" --set operator.enabled=true --wait --timeout 4m
kubectl -n "$NS" rollout status deploy/rolloutlab-operator --timeout 180s
kubectl -n "$NS" rollout status deploy/rolloutlab-worker --timeout 180s

step "warehouse rehearsal through the worker's kube lab runner"
W=(kubectl -n "$NS" exec deploy/rolloutlab-worker --)
"${W[@]}" rm -rf /tmp/e2e-warehouse /tmp/e2e-home
"${W[@]}" cp -r /opt/rolloutlab/examples/warehouse /tmp/e2e-warehouse
printf '{"images": {"api-v1": "%s", "api-v2": "%s", "postgres-17": "%s"}}\n' "$PIN_V1" "$PIN_V2" "$PIN_PG" |
  kubectl -n "$NS" exec -i deploy/rolloutlab-worker -- tee /tmp/e2e-warehouse/rolloutlab.lock.json >/dev/null
# Lab namespaces the rehearsal creates: a watch records every rl-* namespace added during the run,
# so even a lab that lived for seconds is evidence that the kube runtime ran (RL-FR-35).
kubectl get ns -l io.rolloutlab.lab -o name >"$WORK/ns-before"
kubectl get ns -l io.rolloutlab.lab --watch-only -o name >"$WORK/ns-seen" 2>/dev/null &
watch_pid=$!
# A private file store for this run, so the chart's own worker process never claims the campaign.
set +e
"${W[@]}" env -u ROLLOUTLAB_DATABASE_URL_FILE ROLLOUTLAB_HOME=/tmp/e2e-home \
  rolloutlab -o json rehearse --dir /tmp/e2e-warehouse --spec release.yaml --approve --timeout 40m >"$WORK/result.json"
rc=$?
set -e
verdict="$(jq -r '.verdict // empty' "$WORK/result.json")"
runtime="$(jq -r '[.. | objects | .labRuntime? // empty] | first // empty' "$WORK/result.json")"
echo "rehearsal exit $rc, verdict ${verdict:-none}, lab runtime ${runtime:-unrecorded}"
if [ "$verdict" != TESTED_PASS ]; then
  jq . "$WORK/result.json" >&2 || cat "$WORK/result.json" >&2
  echo "kind-e2e: expected TESTED_PASS from the kube lab" >&2
  exit 1
fi
if [ "$runtime" != kube ]; then
  echo "kind-e2e: the result records lab runtime '${runtime:-none}', expected kube" >&2
  exit 1
fi

step "lab namespaces are torn down"
for _ in $(seq 1 60); do
  left="$(kubectl get ns -l io.rolloutlab.lab -o name | wc -l)"
  [ "$left" -eq 0 ] && break
  sleep 2
done
[ "$left" -eq 0 ] || { echo "kind-e2e: lab namespaces left behind" >&2; kubectl get ns -l io.rolloutlab.lab >&2; exit 1; }
kill "$watch_pid" 2>/dev/null || true
wait "$watch_pid" 2>/dev/null || true
created="$(sort -u "$WORK/ns-seen" | grep '^namespace/rl-' | grep -vxF -f "$WORK/ns-before" | wc -l || true)"
echo "lab namespaces created and deleted during the rehearsal: $created"
[ "$created" -ge 1 ] || { echo "kind-e2e: no rl-* lab namespace was created during the rehearsal" >&2; exit 1; }
echo "kind-e2e: ok (TESTED_PASS recorded on lab runtime kube, $created lab namespace(s) created and deleted, chart with TLS and operator, restricted lab objects admitted)"
