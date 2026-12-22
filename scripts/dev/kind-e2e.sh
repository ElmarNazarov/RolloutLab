#!/usr/bin/env bash
# Kind end-to-end run of the Kubernetes profile (RL-FR-35, RL-T-29). It creates a disposable kind
# cluster from deploy/kind/kind-config.yaml, loads locally built images, runs the kind admission
# and lab tests (internal/lab/kind_test.go) against the real API server, installs the Helm chart
# with worker.labMode=kube, a TLS secret and the RehearsalRun operator, checks that the OIDC egress
# policy is admitted by the API server, rehearses the warehouse example through the worker pod's
# kube lab runner and fails unless the verdict is TESTED_PASS, then rehearses the warehouse with an
# apache/kafka broker, Memcached and delay and stall faults through the API's delay proxy pods
# (deploy/kind/rehearsal-faults) and fails unless that is TESTED_PASS too, the traces record both
# proxy faults and proxy pods ran. Image pins carry the VOLUME paths read from the node's image
# metadata. Finally it runs the RL-NFR-08 fairness and overload load script (benchmarks/load/fairness.js,
# pinned k6 image) against the chart's API with model-mode campaigns, writes
# benchmarks/results/fairness-kind.json and the API and worker /metrics snapshots, and fails unless
# the k6 thresholds pass (ROLLOUTLAB_KIND_FAIRNESS=0 skips this step). The cluster is deleted at the end (ROLLOUTLAB_KIND_KEEP=1 keeps it). Nothing here talks to a non-kind cluster: the kubeconfig is a
# private file written by kind for this cluster only.
#
# Dedicated lab nodes and drills (RL-FR-35, RL-NFR-12, RL-T-29; specification sections 11 and 13): the
# cluster has a control plane, a dedicated lab node ($CLUSTER-worker, labelled and tainted
# rolloutlab.io/lab=true) and a general worker ($CLUSTER-worker2); the chart runs with
# deploy/kind/values-lab-nodes.yaml (requireDedicatedNodes). The script fails unless
#   - every lab pod seen during the kind tests and the rehearsals ran on the lab node, none elsewhere,
#     and no control-plane pod runs on the lab node;
#   - a rehearsal is refused (INFRA_ERROR or INCONCLUSIVE, never TESTED_PASS, no lab namespace
#     created) when the lab label is removed and when the lab taint is removed;
#   - node loss: the lab node container is stopped mid-campaign; the campaign ends without a pass,
#     records the lost lab pods as an infrastructure error and leaves no live lease; after the node
#     returns, lab namespaces are cleaned up and "rolloutlab retry" of that campaign is TESTED_PASS;
#   - restore drill: the metadata database (pg_dump) and the state volume (CAS, signing key) are
#     backed up, destroyed and restored; campaigns, verdicts, matrix and the signed bundle are intact
#     and the bundle is still trusted.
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
KAFKA_IMAGE=apache/kafka:3.9.0
MC_IMAGE=memcached:1.6-alpine
K6_IMAGE=grafana/k6:2.4.0@sha256:d41bb79cd8de5a7ad619b53570e3712633e8bff0937010a5c6c57a4747e7a276
VOL_IMAGE=rolloutlab-kind/volume-app:e2e

for tool in docker kind kubectl helm jq openssl curl; do
  command -v "$tool" >/dev/null || { echo "kind-e2e: $tool is required" >&2; exit 2; }
done

pf_pid=""
placement_pid=""
loss_pid=""
fair_pf_pids=""
watch_pid=""
proxy_watch_pid=""
cleanup() {
  status=$?
  [ -n "$pf_pid" ] && kill "$pf_pid" 2>/dev/null || true
  for p in $fair_pf_pids; do kill "$p" 2>/dev/null || true; done
  [ -n "$watch_pid" ] && kill "$watch_pid" 2>/dev/null || true
  [ -n "$proxy_watch_pid" ] && kill "$proxy_watch_pid" 2>/dev/null || true
  [ -n "$placement_pid" ] && kill "$placement_pid" 2>/dev/null || true
  [ -n "$loss_pid" ] && kill "$loss_pid" 2>/dev/null || true
  # A drill that failed with the lab node stopped must not leave it stopped for the diagnostics.
  [ -n "${LAB_NODE:-}" ] && docker start "$LAB_NODE" >/dev/null 2>&1 || true
  if [ "$status" -ne 0 ] && [ -f "$KUBECONFIG" ]; then
    kubectl get pods -A -o wide >&2 || true
    kubectl get ns -l io.rolloutlab.lab >&2 || true
    kubectl -n "$NS" logs deploy/rolloutlab-worker --tail 200 >&2 || true
    kubectl -n "$NS" logs deploy/rolloutlab-api --tail 20 >&2 || true
    kubectl get events -A --sort-by=.lastTimestamp 2>/dev/null | tail -n 60 >&2 || true
    kubectl get nodes -o wide >&2 || true
    kubectl describe node "$CLUSTER-worker" 2>/dev/null | sed -n '/Taints/p;/Allocated resources/,/Events/p' >&2 || true
  fi
  if [ "${ROLLOUTLAB_KIND_KEEP:-0}" != 1 ]; then
    kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
  fi
  rm -rf "$WORK"
  exit "$status"
}
trap cleanup EXIT

step() { echo "== $*"; }

step "kind cluster $CLUSTER (control plane, dedicated lab node, general worker)"
kind create cluster --name "$CLUSTER" --config deploy/kind/kind-config.yaml --kubeconfig "$KUBECONFIG" --wait 180s
kubectl config use-context "$CTX" >/dev/null
LAB_NODE="$CLUSTER-worker"
GENERAL_NODE="$CLUSTER-worker2"
LAB_LABEL=rolloutlab.io/lab
LAB_TAINT="rolloutlab.io/lab=true:NoSchedule"
nodes="$(kubectl get nodes -o name | wc -l)"
[ "$nodes" -eq 3 ] || { echo "kind-e2e: expected 3 nodes, got $nodes" >&2; exit 1; }
kubectl get nodes -o wide
lab_taint_of() { kubectl get node "$1" -o json | jq -r '[.spec.taints[]? | select(.key == "rolloutlab.io/lab" and .value == "true" and .effect == "NoSchedule")] | length'; }
[ "$(kubectl get node "$LAB_NODE" -o jsonpath='{.metadata.labels.rolloutlab\.io/lab}')" = true ] || { echo "kind-e2e: $LAB_NODE lacks the lab label" >&2; exit 1; }
[ "$(lab_taint_of "$LAB_NODE")" = 1 ] || { echo "kind-e2e: $LAB_NODE lacks the lab taint" >&2; exit 1; }
[ -z "$(kubectl get node "$GENERAL_NODE" -o jsonpath='{.metadata.labels.rolloutlab\.io/lab}')" ] && [ "$(lab_taint_of "$GENERAL_NODE")" = 0 ] ||
  { echo "kind-e2e: $GENERAL_NODE must be a general (non-lab) node" >&2; exit 1; }
echo "lab node $LAB_NODE (label $LAB_LABEL=true, taint $LAB_TAINT); general node $GENERAL_NODE"
# Every lab pod (label io.rolloutlab.lab) that gets bound to a node is recorded from here on, through
# the kind tests and the rehearsals; the placement check below fails on any lab pod off the lab node.
kubectl get pods -A -l io.rolloutlab.lab --watch -o custom-columns=NS:.metadata.namespace,POD:.metadata.name,NODE:.spec.nodeName --no-headers \
  >"$WORK/placement" 2>/dev/null &
placement_pid=$!

if [ "${ROLLOUTLAB_KIND_SKIP_BUILD:-0}" != 1 ]; then
  step "build images"
  docker build -q -f deploy/docker/Dockerfile -t rolloutlab/rolloutlab:dev .
  docker build -q -t rolloutlab-example/warehouse-api:v1 examples/warehouse/app/v1
  docker build -q -t rolloutlab-example/warehouse-api:v2 examples/warehouse/app/v2
fi
# A pulled multi-platform image keeps an index whose other platforms have no local content, which
# kind's "ctr images import --all-platforms" refuses ("content digest ... not found"). Rebuilding it
# FROM itself yields a single-platform image under the same name, like the locally built images.
for img in "$PG_IMAGE" "$FLYWAY_IMAGE" "$KAFKA_IMAGE" "$MC_IMAGE"; do
  docker pull -q "$img"
  printf 'FROM %s\n' "$img" | docker build -q -t "$img" - >/dev/null
done
# An application-like image with a VOLUME of its own and a numeric non-root user: the kube lab
# must make the VOLUME paths recorded with its pin writable (RL-FR-35).
printf 'FROM %s\nVOLUME /srv/rl-data\nUSER 999:999\n' "$PG_IMAGE" | docker build -q -t "$VOL_IMAGE" - >/dev/null
step "load images"
kind load docker-image --name "$CLUSTER" rolloutlab/rolloutlab:dev rolloutlab-example/warehouse-api:v1 rolloutlab-example/warehouse-api:v2 \
  "$PG_IMAGE" "$FLYWAY_IMAGE" "$KAFKA_IMAGE" "$MC_IMAGE" "$VOL_IMAGE"

# Pins come from the lab node's own image store: the kube lab runs images by content ID only
# (imagePullPolicy Never), so the pinned ID is exactly what the node starts.
pin() { docker exec "$LAB_NODE" crictl inspecti -o json "$1" | jq -er .status.id; }
# VOLUME paths come from the image configuration in the node's image store (the Kubernetes API
# cannot read it). Whether the image ships content under one is probed on the node too, by mounting
# the node's own image read-only with ctr (the content that runs; a local Docker image ID is not
# comparable with the node's ID under Docker's containerd image store) (RL-FR-35, RL-FR-11).
node_volumes() { docker exec "$LAB_NODE" crictl inspecti -o json "$1" | jq -r '(.info.imageSpec.config.Volumes // {}) | keys[]'; }
pinned_volumes() { # <node ref> <pin> -> JSON list of {path, shipsContent}
  local node_ref="$1" want="$2" id p ships out='[]' paths mnt="/tmp/rolloutlab-volume-probe"
  id="$(pin "$node_ref")"
  [ "$id" = "$want" ] || { echo "kind-e2e: node image $node_ref is $id, pinned $want" >&2; return 1; }
  paths="$(node_volumes "$node_ref")"
  if [ -n "$paths" ]; then
    docker exec "$LAB_NODE" mkdir -p "$mnt"
    docker exec "$LAB_NODE" ctr -n k8s.io images mount "$node_ref" "$mnt" >/dev/null
    for p in $paths; do
      ships=false
      if [ -n "$(docker exec "$LAB_NODE" find "$mnt$p" -mindepth 1 -print -quit 2>/dev/null)" ]; then ships=true; fi
      out="$(jq -c --arg p "$p" --argjson ships "$ships" \
        '. + [{path: $p} + (if $ships then {shipsContent: true} else {} end)]' <<<"$out")"
    done
    docker exec "$LAB_NODE" ctr -n k8s.io images unmount --rm "$mnt" >/dev/null
  fi
  echo "$out"
}
PIN_PG="$(pin docker.io/library/$PG_IMAGE)"
PIN_FW="$(pin docker.io/$FLYWAY_IMAGE)"
PIN_V1="$(pin docker.io/rolloutlab-example/warehouse-api:v1)"
PIN_V2="$(pin docker.io/rolloutlab-example/warehouse-api:v2)"
PIN_KAFKA="$(pin docker.io/$KAFKA_IMAGE)"
PIN_MC="$(pin docker.io/library/$MC_IMAGE)"
PIN_VOL="$(pin docker.io/$VOL_IMAGE)"
PIN_RL="$(pin docker.io/rolloutlab/rolloutlab:dev)"
VOLS_PG="$(pinned_volumes docker.io/library/$PG_IMAGE "$PIN_PG")"
VOLS_V1="$(pinned_volumes docker.io/rolloutlab-example/warehouse-api:v1 "$PIN_V1")"
VOLS_V2="$(pinned_volumes docker.io/rolloutlab-example/warehouse-api:v2 "$PIN_V2")"
VOLS_KAFKA="$(pinned_volumes docker.io/$KAFKA_IMAGE "$PIN_KAFKA")"
VOLS_MC="$(pinned_volumes docker.io/library/$MC_IMAGE "$PIN_MC")"
VOL_PATHS="$(node_volumes docker.io/$VOL_IMAGE | paste -sd, -)"
echo "pinned VOLUMEs: postgres $VOLS_PG, kafka $VOLS_KAFKA, memcached $VOLS_MC, volume image $VOL_PATHS"
case ",$VOL_PATHS," in *,/srv/rl-data,*) ;; *) echo "kind-e2e: node image metadata of $VOL_IMAGE lacks VOLUME /srv/rl-data ($VOL_PATHS)" >&2; exit 1 ;; esac

step "kind admission and lab tests (internal/lab/kind_test.go)"
test_env=(ROLLOUTLAB_TEST_KIND=1 ROLLOUTLAB_KIND_CONTEXT="$CTX" ROLLOUTLAB_KIND_POSTGRES_IMAGE="$PIN_PG" ROLLOUTLAB_KIND_FLYWAY_IMAGE="$PIN_FW" CGO_ENABLED=0
  ROLLOUTLAB_KIND_KAFKA_IMAGE="$PIN_KAFKA" ROLLOUTLAB_KIND_MEMCACHED_IMAGE="$PIN_MC" ROLLOUTLAB_KIND_PROXY_IMAGE="$PIN_RL"
  ROLLOUTLAB_KIND_VOLUME_IMAGE="$PIN_VOL" ROLLOUTLAB_KIND_VOLUME_PATHS="$VOL_PATHS"
  ROLLOUTLAB_KIND_LAB_NODE_SELECTOR="$LAB_LABEL=true" ROLLOUTLAB_KIND_LAB_TOLERATIONS="$LAB_TAINT")
if command -v go >/dev/null; then
  env "${test_env[@]}" go test -count=1 -v -run 'TestKind' ./internal/lab/
else
  MSYS_NO_PATHCONV=1 docker run --rm --network host -v "$ROOT:/src" -v "$KUBECONFIG:/kubeconfig:ro" -w /src \
    -e KUBECONFIG=/kubeconfig $(printf -- '-e %s ' "${test_env[@]}") "$GO_IMAGE" go test -count=1 -v -run 'TestKind' ./internal/lab/
fi

step "metadata database and secrets"
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f -
# The metadata database runs off the lab node (the lab taint keeps it off) and is re-created empty
# by the restore drill below.
apply_metadata_db() {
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
}
apply_metadata_db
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
  # /tmp/fairness holds the RL-NFR-08 fairness registries written into the API pod (emptyDir /tmp).
  echo "  registryRoots: /registries:/tmp/fairness"
  echo "metrics: {enabled: true}"
  echo "worker:"
  echo "  labMode: kube"
  echo "  kube:"
  echo "    apiServerCIDRs:"
  for ip in $API_IPS; do echo "      - $ip/32"; done
} >"$WORK/values.yaml"

step "OIDC egress policy is admitted by the API server (server-side dry run)"
helm template rolloutlab deploy/helm/rolloutlab -n "$NS" -f deploy/kind/values-lab-nodes.yaml -f "$WORK/values.yaml" \
  --set api.oidc.issuer=https://idp.example.test --set 'api.oidc.egressCIDRs={192.0.2.0/24}' \
  --show-only templates/control-plane.yaml | kubectl -n "$NS" apply --dry-run=server -f - >/dev/null
helm template rolloutlab deploy/helm/rolloutlab -n "$NS" -f deploy/kind/values-lab-nodes.yaml -f "$WORK/values.yaml" \
  --set api.oidc.issuer=https://idp.example.test --set 'api.oidc.egressCIDRs={192.0.2.0/24}' \
  --show-only templates/control-plane.yaml | grep -q "name: rolloutlab-api-oidc-egress"

step "install the chart (worker.labMode=kube, TLS)"
helm upgrade --install rolloutlab deploy/helm/rolloutlab -n "$NS" -f deploy/kind/values-lab-nodes.yaml -f "$WORK/values.yaml" --wait --timeout 6m
kubectl -n "$NS" rollout status deploy/rolloutlab-api --timeout 180s
kubectl -n "$NS" rollout status deploy/rolloutlab-worker --timeout 180s

step "control plane keeps off the dedicated lab node"
# Only DaemonSet pods (CNI, kube-proxy) and lab pods may run on the lab node.
offenders="$(kubectl get pods -A --field-selector "spec.nodeName=$LAB_NODE" -o json |
  jq -r '.items[] | select((.metadata.namespace | startswith("rl-")) | not) | select(([.metadata.ownerReferences[]? | .kind] | index("DaemonSet")) | not) | "\(.metadata.namespace)/\(.metadata.name)"')"
[ -z "$offenders" ] || { echo "kind-e2e: non-lab pods on the lab node $LAB_NODE: $offenders" >&2; exit 1; }
kubectl -n "$NS" get pods -o wide
for d in rolloutlab-api rolloutlab-worker; do
  node="$(kubectl -n "$NS" get pods -l "app.kubernetes.io/name=$d" -o jsonpath='{.items[0].spec.nodeName}')"
  [ "$node" != "$LAB_NODE" ] || { echo "kind-e2e: $d runs on the lab node" >&2; exit 1; }
  echo "$d on $node"
done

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
helm upgrade --install rolloutlab deploy/helm/rolloutlab -n "$NS" -f deploy/kind/values-lab-nodes.yaml -f "$WORK/values.yaml" --set operator.enabled=true --wait --timeout 4m
kubectl -n "$NS" rollout status deploy/rolloutlab-operator --timeout 180s
kubectl -n "$NS" rollout status deploy/rolloutlab-worker --timeout 180s

W=(kubectl -n "$NS" exec deploy/rolloutlab-worker --)

# rehearse <label> <registry dir in the worker> <home>: rehearses release.yaml through the worker's
# kube lab runner with a private file store (so the chart's own worker process never claims the
# campaign) and fails unless the verdict is TESTED_PASS on lab runtime kube, at least one rl-* lab
# namespace was created during the run (a watch records even a lab that lived for seconds) and every
# lab namespace is gone afterwards (RL-FR-35).
rehearse() {
  local label="$1" dir="$2" home="$3" rc verdict runtime left created
  kubectl get ns -l io.rolloutlab.lab -o name >"$WORK/ns-before"
  kubectl get ns -l io.rolloutlab.lab --watch-only -o name >"$WORK/ns-seen" 2>/dev/null &
  watch_pid=$!
  set +e
  "${W[@]}" env -u ROLLOUTLAB_DATABASE_URL_FILE ROLLOUTLAB_HOME="$home" \
    rolloutlab -o json rehearse --dir "$dir" --spec release.yaml --approve --timeout 40m >"$WORK/result.json"
  rc=$?
  set -e
  verdict="$(jq -r '.verdict // empty' "$WORK/result.json")"
  runtime="$(jq -r '[.. | objects | .labRuntime? // empty] | first // empty' "$WORK/result.json")"
  echo "$label: rehearsal exit $rc, verdict ${verdict:-none}, lab runtime ${runtime:-unrecorded}"
  if [ "$verdict" != TESTED_PASS ]; then
    jq . "$WORK/result.json" >&2 || cat "$WORK/result.json" >&2
    echo "kind-e2e: $label: expected TESTED_PASS from the kube lab" >&2
    exit 1
  fi
  if [ "$runtime" != kube ]; then
    echo "kind-e2e: $label: the result records lab runtime '${runtime:-none}', expected kube" >&2
    exit 1
  fi
  for _ in $(seq 1 60); do
    left="$(kubectl get ns -l io.rolloutlab.lab -o name | wc -l)"
    [ "$left" -eq 0 ] && break
    sleep 2
  done
  [ "$left" -eq 0 ] || { echo "kind-e2e: $label: lab namespaces left behind" >&2; kubectl get ns -l io.rolloutlab.lab >&2; exit 1; }
  kill "$watch_pid" 2>/dev/null || true
  wait "$watch_pid" 2>/dev/null || true
  watch_pid=""
  created="$(sort -u "$WORK/ns-seen" | grep '^namespace/rl-' | grep -vxF -f "$WORK/ns-before" | wc -l || true)"
  echo "$label: lab namespaces created and deleted during the rehearsal: $created"
  [ "$created" -ge 1 ] || { echo "kind-e2e: $label: no rl-* lab namespace was created during the rehearsal" >&2; exit 1; }
  CREATED="$created"
}

step "warehouse rehearsal through the worker's kube lab runner"
"${W[@]}" rm -rf /tmp/e2e-warehouse /tmp/e2e-home
"${W[@]}" cp -r /opt/rolloutlab/examples/warehouse /tmp/e2e-warehouse
jq -n --arg v1 "$PIN_V1" --arg v2 "$PIN_V2" --arg pg "$PIN_PG" \
  --argjson vv1 "$VOLS_V1" --argjson vv2 "$VOLS_V2" --argjson vpg "$VOLS_PG" \
  '{images: {"api-v1": $v1, "api-v2": $v2, "postgres-17": $pg}, volumes: {"api-v1": $vv1, "api-v2": $vv2, "postgres-17": $vpg}}' |
  kubectl -n "$NS" exec -i deploy/rolloutlab-worker -- tee /tmp/e2e-warehouse/rolloutlab.lock.json >/dev/null
rehearse warehouse /tmp/e2e-warehouse /tmp/e2e-home
WAREHOUSE_CREATED="$CREATED"

step "fault rehearsal: Kafka, Memcached, delay and stall through delay proxy pods (deploy/kind/rehearsal-faults)"
"${W[@]}" rm -rf /tmp/e2e-faults /tmp/e2e-faults-home
"${W[@]}" cp -r /opt/rolloutlab/examples/warehouse /tmp/e2e-faults
for f in rolloutlab.yaml deploy/compose.v1.yaml deploy/compose.v2.yaml workloads/warehouse-flow-v1.yaml; do
  kubectl -n "$NS" exec -i deploy/rolloutlab-worker -- tee "/tmp/e2e-faults/$f" <"deploy/kind/rehearsal-faults/$f" >/dev/null
done
jq -n --arg v1 "$PIN_V1" --arg v2 "$PIN_V2" --arg pg "$PIN_PG" --arg kf "$PIN_KAFKA" --arg mc "$PIN_MC" \
  --argjson vv1 "$VOLS_V1" --argjson vv2 "$VOLS_V2" --argjson vpg "$VOLS_PG" --argjson vkf "$VOLS_KAFKA" --argjson vmc "$VOLS_MC" \
  '{images: {"api-v1": $v1, "api-v2": $v2, "postgres-17": $pg, "kafka-3": $kf, "memcached-1": $mc},
    volumes: {"api-v1": $vv1, "api-v2": $vv2, "postgres-17": $vpg, "kafka-3": $vkf, "memcached-1": $vmc}}' |
  kubectl -n "$NS" exec -i deploy/rolloutlab-worker -- tee /tmp/e2e-faults/rolloutlab.lock.json >/dev/null
# Every delay proxy pod the runs start is recorded, so the faults are known to have gone through
# proxy pods on the cluster.
kubectl get pods -A -l io.rolloutlab.role=proxy --watch-only -o name >"$WORK/proxies-seen" 2>/dev/null &
proxy_watch_pid=$!
rehearse faults /tmp/e2e-faults /tmp/e2e-faults-home
FAULTS_CREATED="$CREATED"
kill "$proxy_watch_pid" 2>/dev/null || true
wait "$proxy_watch_pid" 2>/dev/null || true
proxy_watch_pid=""
proxies="$(sort -u "$WORK/proxies-seen" | grep -c '^pod/' || true)"
echo "faults: delay proxy pods started: $proxies"
[ "$proxies" -ge 1 ] || { echo "kind-e2e: faults: no delay proxy pod ran" >&2; exit 1; }
# The run traces (file store of this run) record both faults as injected through the proxy.
for mode in "mode proxy-latency: added 150 ms latency" "mode proxy-stall: held all traffic forwarded through the delay proxy"; do
  if ! "${W[@]}" grep -rqF "$mode" /tmp/e2e-faults-home; then
    echo "kind-e2e: faults: no trace records '$mode'" >&2
    exit 1
  fi
done
step "dedicated lab nodes: every lab pod ran on $LAB_NODE"
kill "$placement_pid" 2>/dev/null || true
wait "$placement_pid" 2>/dev/null || true
placement_pid=""
placed="$(awk '$3 != "<none>" && $3 != "" {print $1"/"$2" "$3}' "$WORK/placement" | sort -u)"
total="$(cut -d' ' -f1 <<<"$placed" | sort -u | grep -c . || true)"
elsewhere="$(awk -v lab="$LAB_NODE" '$2 != lab' <<<"$placed" || true)"
echo "lab pods bound during the kind tests and rehearsals: $total (all on $LAB_NODE unless listed below)"
[ "$total" -ge 10 ] || { echo "kind-e2e: only $total lab pods were seen; the placement watch did not work" >&2; exit 1; }
[ -z "$elsewhere" ] || { echo "kind-e2e: lab pods ran off the dedicated lab node:" >&2; echo "$elsewhere" >&2; exit 1; }
offenders="$(kubectl get pods -A --field-selector "spec.nodeName=$LAB_NODE" -o json |
  jq -r '.items[] | select((.metadata.namespace | startswith("rl-")) | not) | select(([.metadata.ownerReferences[]? | .kind] | index("DaemonSet")) | not) | "\(.metadata.namespace)/\(.metadata.name)"')"
[ -z "$offenders" ] || { echo "kind-e2e: non-lab pods on the lab node $LAB_NODE: $offenders" >&2; exit 1; }

# refused <label> <expected text>: a warehouse rehearsal (private file store) must be refused by the
# dedicated-node check: verdict INFRA_ERROR or INCONCLUSIVE (never TESTED_PASS), the refusal text in
# the result, and no lab namespace created.
refused() {
  local label="$1" want="$2" rc verdict created
  kubectl get ns -l io.rolloutlab.lab -o name >"$WORK/ns-before"
  kubectl get ns -l io.rolloutlab.lab --watch-only -o name >"$WORK/ns-seen" 2>/dev/null &
  watch_pid=$!
  "${W[@]}" rm -rf /tmp/e2e-refused-home
  set +e
  "${W[@]}" env -u ROLLOUTLAB_DATABASE_URL_FILE ROLLOUTLAB_HOME=/tmp/e2e-refused-home \
    rolloutlab -o json rehearse --dir /tmp/e2e-warehouse --spec release.yaml --approve --timeout 20m >"$WORK/refused.json"
  rc=$?
  set -e
  kill "$watch_pid" 2>/dev/null || true
  wait "$watch_pid" 2>/dev/null || true
  watch_pid=""
  verdict="$(jq -r '.verdict // empty' "$WORK/refused.json")"
  echo "$label: rehearsal exit $rc, verdict ${verdict:-none}"
  jq -r '[.. | objects | .infraError? // empty] | unique[]' "$WORK/refused.json" | head -n 3
  case "$verdict" in
    INFRA_ERROR|INCONCLUSIVE) ;;
    *) jq . "$WORK/refused.json" >&2 || cat "$WORK/refused.json" >&2; echo "kind-e2e: $label: expected a refusal (INFRA_ERROR/INCONCLUSIVE), got '${verdict:-none}'" >&2; exit 1 ;;
  esac
  grep -qF "$want" "$WORK/refused.json" || { echo "kind-e2e: $label: the result does not record the refusal '$want'" >&2; exit 1; }
  created="$(sort -u "$WORK/ns-seen" | grep '^namespace/rl-' | grep -vxF -f "$WORK/ns-before" | wc -l || true)"
  [ "$created" -eq 0 ] || { echo "kind-e2e: $label: $created lab namespace(s) were created despite the refusal" >&2; exit 1; }
  echo "$label: refused before any lab namespace was created"
}

step "dedicated lab nodes: refusal when the lab label is removed from $LAB_NODE"
kubectl label node "$LAB_NODE" "$LAB_LABEL-"
refused "label removed" "no node carries the lab node labels"
kubectl label node "$LAB_NODE" "$LAB_LABEL=true"

step "dedicated lab nodes: refusal when the lab taint is removed from $LAB_NODE"
kubectl taint node "$LAB_NODE" "$LAB_TAINT-"
refused "taint removed" "no NoSchedule/NoExecute taint the lab tolerates"
kubectl taint node "$LAB_NODE" "$LAB_TAINT"

# The node-loss and restore drills use the chart's shared metadata (PostgreSQL) and state volume:
# whichever worker process claims the campaign (this CLI or the chart's worker in the same pod) runs
# it on the same kube lab, and the restore drill below restores exactly these records.
lab_pods_on_node() { kubectl get pods -A -l io.rolloutlab.lab --field-selector "spec.nodeName=$LAB_NODE,status.phase=Running" -o name | wc -l; }
step "RL-T-29 node loss: stop the lab node container mid-campaign"
"${W[@]}" rm -rf /tmp/e2e-shared
"${W[@]}" cp -r /tmp/e2e-warehouse /tmp/e2e-shared
(
  set +e
  "${W[@]}" rolloutlab -o json rehearse --dir /tmp/e2e-shared --spec release.yaml --approve --timeout 30m >"$WORK/nodeloss.json" 2>"$WORK/nodeloss.err"
  echo $? >"$WORK/nodeloss.rc"
) &
loss_pid=$!
for _ in $(seq 1 600); do
  [ "$(lab_pods_on_node)" -ge 1 ] && break
  kill -0 "$loss_pid" 2>/dev/null || break
  sleep 1
done
[ "$(lab_pods_on_node)" -ge 1 ] || { cat "$WORK/nodeloss.err" >&2 || true; echo "kind-e2e: node loss: no lab pod ran on $LAB_NODE" >&2; exit 1; }
kubectl get pods -A -l io.rolloutlab.lab -o wide
running_at_stop="$(lab_pods_on_node)"
docker stop "$LAB_NODE" >/dev/null
stopped_at=$(date +%s)
echo "node loss: stopped $LAB_NODE with $running_at_stop lab pod(s) running on it"
wait "$loss_pid" || true
loss_pid=""
echo "node loss: campaign ended $(( $(date +%s) - stopped_at ))s after the node was stopped (exit $(cat "$WORK/nodeloss.rc"))"
LOSS_VERDICT="$(jq -r '.verdict // empty' "$WORK/nodeloss.json")"
LOSS_ID="$(jq -r '.campaignId // empty' "$WORK/nodeloss.json")"
echo "node loss: campaign ${LOSS_ID:-?} verdict ${LOSS_VERDICT:-none}"
jq -r '[.. | objects | .infraError? // empty] | unique[]' "$WORK/nodeloss.json" | head -n 5
case "$LOSS_VERDICT" in
  INFRA_ERROR|INCONCLUSIVE) ;;
  *) cat "$WORK/nodeloss.err" >&2; jq . "$WORK/nodeloss.json" >&2 || cat "$WORK/nodeloss.json" >&2
     echo "kind-e2e: node loss: expected an infrastructure outcome, got '${LOSS_VERDICT:-none}' (never a pass)" >&2; exit 1 ;;
esac
[ -n "$LOSS_ID" ] || { echo "kind-e2e: node loss: no campaign id in the result" >&2; exit 1; }
# The lost lab pods are named as an infrastructure error (lab.LostChecker, the exec watch, or the
# dedicated-node check refusing while no lab node is Ready).
jq -e '[.. | objects | .infraError? // empty] | map(select(test("lost|not Ready|no dedicated lab node"))) | length > 0' "$WORK/nodeloss.json" >/dev/null ||
  { echo "kind-e2e: node loss: no run records the lost lab node" >&2; exit 1; }
"${W[@]}" rolloutlab -o json status "$LOSS_ID" >"$WORK/nodeloss-status.json"
jq -e '(.state | IN("COMPLETED", "FAILED")) and ((.lease == null) or (.lease.released == true))' "$WORK/nodeloss-status.json" >/dev/null ||
  { jq . "$WORK/nodeloss-status.json" >&2; echo "kind-e2e: node loss: campaign not terminal or still holds a live lease" >&2; exit 1; }
echo "node loss: campaign $LOSS_ID is $(jq -r .state "$WORK/nodeloss-status.json") with verdict $(jq -r .verdict "$WORK/nodeloss-status.json") and no live lease"

step "RL-T-29 node return: restart $LAB_NODE, lab namespaces cleaned up, retry the campaign"
docker start "$LAB_NODE" >/dev/null
kubectl wait --for=condition=Ready "node/$LAB_NODE" --timeout 300s
for _ in $(seq 1 150); do
  left="$(kubectl get ns -l io.rolloutlab.lab -o name | wc -l)"
  [ "$left" -eq 0 ] && break
  sleep 2
done
[ "$left" -eq 0 ] || { kubectl get ns -l io.rolloutlab.lab >&2; kubectl get pods -A -l io.rolloutlab.lab -o wide >&2; echo "kind-e2e: node return: lab namespaces of the lost campaign were not cleaned up" >&2; exit 1; }
echo "node return: $LAB_NODE Ready, no lab namespace left"
# An INFRA_ERROR campaign is retried as a new attempt linked to it (rolloutlab retry, same release
# snapshot); any other non-pass outcome is re-run from the same registry.
set +e
if [ "$LOSS_VERDICT" = INFRA_ERROR ]; then
  "${W[@]}" rolloutlab -o json retry "$LOSS_ID" --timeout 40m >"$WORK/retry.json"
else
  "${W[@]}" rolloutlab -o json rehearse --dir /tmp/e2e-shared --spec release.yaml --approve --timeout 40m >"$WORK/retry.json"
fi
rc=$?
set -e
RETRY_ID="$(jq -r '.campaignId // empty' "$WORK/retry.json")"
RETRY_VERDICT="$(jq -r '.verdict // empty' "$WORK/retry.json")"
echo "node return: retry ${RETRY_ID:-?} of $LOSS_ID exit $rc verdict ${RETRY_VERDICT:-none}"
[ "$RETRY_VERDICT" = TESTED_PASS ] || { jq . "$WORK/retry.json" >&2 || cat "$WORK/retry.json" >&2; echo "kind-e2e: node return: the retry is not TESTED_PASS" >&2; exit 1; }
"${W[@]}" rolloutlab -o json status "$RETRY_ID" >"$WORK/retry-status.json"
jq -e '.bundleId != null and .bundleId != ""' "$WORK/retry-status.json" >/dev/null ||
  { jq . "$WORK/retry-status.json" >&2; echo "kind-e2e: node return: the retry has no bundle" >&2; exit 1; }
if [ "$LOSS_VERDICT" = INFRA_ERROR ]; then
  jq -e --arg orig "$LOSS_ID" '.retryOf == $orig and .attempt >= 2' "$WORK/retry-status.json" >/dev/null ||
    { jq . "$WORK/retry-status.json" >&2; echo "kind-e2e: node return: the retry is not linked to $LOSS_ID" >&2; exit 1; }
fi

step "restore drill: back up the control-plane metadata and state volume"
# A helper pod mounts the state volume (CAS, signing key, bootstrap token) next to the API/worker.
kubectl -n "$NS" apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: {name: state-helper}
spec:
  restartPolicy: Never
  containers:
    - name: helper
      image: $PG_IMAGE
      imagePullPolicy: Never
      command: [sleep, "3600"]
      volumeMounts: [{name: state, mountPath: /state}]
  volumes: [{name: state, persistentVolumeClaim: {claimName: rolloutlab-state}}]
EOF
kubectl -n "$NS" wait --for=condition=Ready pod/state-helper --timeout 180s
H=(kubectl -n "$NS" exec -i state-helper --)
DB=(kubectl -n "$NS" exec -i deploy/metadata-db --)
snapshot() { # <dir>: what must survive the restore
  mkdir -p "$1"
  for id in "$LOSS_ID" "$RETRY_ID"; do
    "${W[@]}" rolloutlab -o json status "$id" | jq -S '{id, state, verdict, attempt, retryOf, bundleId, resultDigest}' >"$1/$id.json"
  done
  "${W[@]}" rolloutlab -o json matrix "$RETRY_ID" | jq -S . >"$1/matrix.json"
  "${W[@]}" rolloutlab -o json export "$RETRY_ID" -f /tmp/restore-bundle.zip | jq -r .sha256 >"$1/bundle.sha256"
}
snapshot "$WORK/before"
"${W[@]}" cat /tmp/restore-bundle.zip >"$WORK/bundle-before.zip"
t0=$(date +%s)
"${DB[@]}" pg_dump -U postgres -Fc rolloutlab >"$WORK/metadata.dump"
"${H[@]}" tar -C /state -czpf - . >"$WORK/state.tgz"
echo "backup: metadata dump $(wc -c <"$WORK/metadata.dump") bytes, state volume $(wc -c <"$WORK/state.tgz") bytes in $(( $(date +%s) - t0 ))s"

step "restore drill: destroy the metadata database and the state volume"
kubectl -n "$NS" delete deploy/metadata-db --wait=true
kubectl -n "$NS" wait --for=delete pod -l app=metadata-db --timeout 120s || true
"${H[@]}" sh -c 'rm -rf /state/* /state/.[!.]* 2>/dev/null; true'
[ "$("${H[@]}" sh -c 'ls -A /state | wc -l')" -eq 0 ] || { echo "kind-e2e: restore drill: state volume not emptied" >&2; exit 1; }
apply_metadata_db
kubectl -n "$NS" rollout status deploy/metadata-db --timeout 180s
for _ in $(seq 1 30); do "${DB[@]}" pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done
lost="$("${DB[@]}" pg_dump -U postgres rolloutlab | grep -c "$LOSS_ID" || true)"
[ "$lost" -eq 0 ] || { echo "kind-e2e: restore drill: the new database still holds the campaign" >&2; exit 1; }
echo "disaster: metadata database re-created empty, state volume emptied"

step "restore drill: restore and verify campaigns and evidence"
r0=$(date +%s)
"${DB[@]}" pg_restore -U postgres -d rolloutlab --no-owner <"$WORK/metadata.dump"
"${H[@]}" tar -C /state -xzpf - <"$WORK/state.tgz"
kubectl -n "$NS" rollout restart deploy/rolloutlab-api deploy/rolloutlab-worker deploy/rolloutlab-operator
for d in rolloutlab-api rolloutlab-worker rolloutlab-operator; do kubectl -n "$NS" rollout status "deploy/$d" --timeout 300s; done
snapshot "$WORK/after"
kubectl -n "$NS" exec -i deploy/rolloutlab-worker -- tee /tmp/bundle-before.zip <"$WORK/bundle-before.zip" >/dev/null
"${W[@]}" rolloutlab -o json inspect /tmp/bundle-before.zip | jq -e '.valid == true and .trusted == true' >/dev/null ||
  { echo "kind-e2e: restore drill: the pre-disaster bundle is not valid and trusted after the restore" >&2; exit 1; }
rto=$(( $(date +%s) - r0 ))
diff -r "$WORK/before" "$WORK/after" || { echo "kind-e2e: restore drill: campaigns or evidence differ after the restore" >&2; exit 1; }
echo "restore drill: campaigns $LOSS_ID ($(jq -r .verdict "$WORK/after/$LOSS_ID.json")) and $RETRY_ID ($(jq -r .verdict "$WORK/after/$RETRY_ID.json")), matrix and bundle identical; pre-disaster bundle valid and trusted; RTO ${rto}s"
kubectl -n "$NS" delete pod state-helper --wait=false >/dev/null


if [ "${ROLLOUTLAB_KIND_FAIRNESS:-1}" = 1 ]; then
  step "RL-NFR-08 fairness and overload on the cluster (k6, model-mode campaigns, chart worker)"
  FAIR_PROJECTS="${PROJECTS:-4}"
  # One registry per project, written into the API pod's /tmp (a registry declares exactly one project).
  kubectl -n "$NS" exec deploy/rolloutlab-api -- sh -c '
    set -e
    n="$1"; i=0; names=""
    while [ "$i" -lt "$n" ]; do names="$names fair-p$i"; i=$((i + 1)); done
    for p in $names fair-noisy; do
      rm -rf "/tmp/fairness/$p"; mkdir -p /tmp/fairness
      cp -R /opt/rolloutlab/examples/warehouse "/tmp/fairness/$p"
      for f in rolloutlab.yaml release.yaml release-negative-nulls.yaml; do
        sed -e "s/^id: demo-order\$/id: $p/" -e "s/^project: demo-order\$/project: $p/" "/opt/rolloutlab/examples/warehouse/$f" >"/tmp/fairness/$p/$f"
      done
    done' sh "$FAIR_PROJECTS"
  kubectl -n "$NS" port-forward svc/rolloutlab-api 18481:8480 >/dev/null 2>&1 &
  fair_pf_pids="$fair_pf_pids $!"
  kubectl -n "$NS" port-forward svc/rolloutlab-api-metrics 19480:9480 >/dev/null 2>&1 &
  fair_pf_pids="$fair_pf_pids $!"
  kubectl -n "$NS" port-forward svc/rolloutlab-worker-metrics 19481:9480 >/dev/null 2>&1 &
  fair_pf_pids="$fair_pf_pids $!"
  for _ in $(seq 1 30); do curl -fsS --cacert "$WORK/tls.crt" --resolve rolloutlab-api:18481:127.0.0.1 https://rolloutlab-api:18481/healthz >/dev/null 2>&1 && break; sleep 1; done
  mkdir -p "$WORK/k6" benchmarks/results
  chmod 777 "$WORK/k6"
  NODES="$(kubectl get nodes -o jsonpath='{range .items[*]}{.metadata.name}({.status.capacity.cpu} cpu, {.status.capacity.memory}) {end}')"
  set +e
  MSYS_NO_PATHCONV=1 docker run --rm --network host -v "$ROOT/benchmarks:/bench:ro" -v "$WORK/k6:/out" -v "$WORK/tls.crt:/ca.crt:ro" \
    -e SSL_CERT_FILE=/ca.crt -e HOSTS=rolloutlab-api=127.0.0.1 -e BASE_URL=https://rolloutlab-api:18481 -e TOKEN="$BOOT" \
    -e RUN_ID="kind-$(date -u +%Y%m%dT%H%M%SZ)" -e REGISTRY_ROOT=/tmp/fairness -e OUT=/out/fairness.json \
    -e PROJECTS="$FAIR_PROJECTS" -e CAMPAIGNS="${CAMPAIGNS:-20}" -e BURST="${BURST:-30}" \
    -e PROFILE="kind cluster $CLUSTER (Helm chart, PostgreSQL metadata, 1 API pod, ${WORKER_REPLICAS:-1} worker pod, model-mode campaigns); nodes: $NODES; host: $(uname -srm)" \
    "$K6_IMAGE" run --quiet /bench/load/fairness.js
  k6rc=$?
  set -e
  curl -fsS http://127.0.0.1:19480/metrics >benchmarks/results/fairness-kind-api-metrics.prom || true
  curl -fsS http://127.0.0.1:19481/metrics >benchmarks/results/fairness-kind-worker-metrics.prom || true
  [ -s "$WORK/k6/fairness.json" ] || { echo "kind-e2e: fairness: k6 wrote no result (exit $k6rc)" >&2; exit 1; }
  cp "$WORK/k6/fairness.json" benchmarks/results/fairness-kind.json
  echo "fairness: wrote benchmarks/results/fairness-kind.json (k6 exit $k6rc)"
  [ "$k6rc" -eq 0 ] || { echo "kind-e2e: fairness: k6 thresholds failed (exit $k6rc)" >&2; exit 1; }
  grep -q '^rolloutlab_lease_acquired_total{reason="queued"} [1-9]' benchmarks/results/fairness-kind-worker-metrics.prom ||
    { echo "kind-e2e: fairness: the worker's /metrics shows no queued lease acquisitions" >&2; exit 1; }
  grep -q '^rolloutlab_admission_rejected_total{project="fair-noisy",reason="queue_full"} [1-9]' benchmarks/results/fairness-kind-api-metrics.prom ||
    { echo "kind-e2e: fairness: the API's /metrics shows no refused submissions" >&2; exit 1; }
fi
echo "kind-e2e: ok (TESTED_PASS on lab runtime kube for the warehouse ($WAREHOUSE_CREATED lab namespace(s)) and for the fault rehearsal with Kafka, Memcached, proxy delay and proxy stall ($FAULTS_CREATED lab namespace(s), $proxies proxy pod(s)); chart with TLS and operator; restricted lab objects admitted; $total lab pods all on the dedicated lab node; refusals without the lab label and without the lab taint; node loss ended $LOSS_VERDICT with no live lease and the retry passed; restore drill intact, RTO ${rto}s; RL-NFR-08 fairness run: ${ROLLOUTLAB_KIND_FAIRNESS:-1})"
