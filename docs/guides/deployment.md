# Deployment profiles

RolloutLab is a lab: every profile keeps the lab away from production credentials and networks.

## Personal: single binary

`rolloutlab serve` with the default memory store (`$ROLLOUTLAB_HOME/state.json`) and the local
CAS. Loopback only unless TLS (`--tls-cert/--tls-key`) or `--plaintext-behind-proxy`.

* **Single process per data dir.** The memory store holds an exclusive lock on
  `state.json.lock`. A second `serve`, `mcp`, `worker` or local CLI command (anything without
  `--server`) on the same `ROLLOUTLAB_HOME` fails with `CONFLICT` "data dir ... is in use by
  another rolloutlab process". Only `status`, `matrix`, `gate`, `recover-check`, `report`, `cancel`,
  `export` and `token` honour `--server`; send those to the running server with
  `--server http://127.0.0.1:8480 --token-file $ROLLOUTLAB_HOME/bootstrap-token` (the bootstrap
  admin token that the first `serve` stores 0600 in the data dir, or a token from
  `token create --server`; release 0.1.1 and earlier take `--token "$(cat …)"` instead). `plan`, `rehearse`, `approve`, `release`, `replay` and `inspect`
  always open the local data dir: use the web UI, REST API or SDK for them while the
  server runs, stop the server, or use PostgreSQL (`ROLLOUTLAB_DATABASE_URL`) for several processes. A filesystem that cannot lock
  (some network shares) fails closed with `INTERNAL` "cannot lock data dir". On platforms other
  than unix and windows the lock is a no-op, so do not share a data dir there.
* `serve` resolves its control listen addresses once, at start-up. When a lab runtime is
  configured but the Docker lab network list fails, `serve` refuses to start with exit `5`
  (`ExitInfra`) instead of running without lab isolation checks.
* Lab runtime: a full campaign (`mode: full`) needs the `compose-pg` runtime. Any other runtime
  profile is `UNSUPPORTED`, both at start and when a worker picks up a queued or re-queued campaign.

## Personal / small team: Compose

```bash
scripts/compose-init.sh          # generates secrets, detects DOCKER_GID, builds, starts, runs doctor --require-lab
```

Services: PostgreSQL 17 metadata (secrets from files), the control plane with an in-process lab
worker (Docker socket — root-equivalent, trusted repositories only), and the web UI. Ports bind to
`127.0.0.1`. Registries are mounted read-write from `deploy/compose/registries`.

* The worker runs as uid 10001 and joins the group `DOCKER_GID`, which must own
  `/var/run/docker.sock` *as seen inside a container* (Linux: usually the host `docker` group, e.g.
  `stat -c %g /var/run/docker.sock`; Docker Desktop: `0`). `compose-init.sh` detects it. If it is
  wrong, the worker cannot reach Docker and every campaign is `MODEL_ONLY`;
  `rolloutlab doctor --require-lab` then exits 5, and `compose-init.sh` fails.
* Secret files are bind-mounted with their host permissions, so they are `0644` inside a `0700`
  `deploy/compose/secrets` directory (the containers run as uid 10001 and 999).

### Team Compose profile: S3-compatible CAS and PITR

```bash
scripts/compose-init.sh --team   # adds deploy/compose/compose.team.yaml
```

The overlay adds MinIO (Chainguard build of MinIO, pinned by digest, no published port), stores
evidence in the bucket `rolloutlab-cas` through the S3 CAS (SHA-256 addressed, every read verified),
and replaces the metadata server with PostgreSQL 17.6 plus `rolloutlab-walarchive`, which archives
every WAL segment to the bucket `rolloutlab-pitr` (`archive_timeout=60`). Take base backups with
`scripts/ops/pitr-basebackup.sh` (cron) and restore with [point-in-time recovery](../operations/pitr.md).
The reference overlay uses the MinIO root credentials (`secrets/cas_access_key`,
`secrets/cas_secret_key`); with shared object storage, give RolloutLab and the archive their own
bucket-scoped users. To use another S3-compatible service, set the `ROLLOUTLAB_CAS_S3_*` and
`ROLLOUTLAB_PITR_S3_*` variables below instead of running MinIO.

### Team Compose profile with a dedicated lab host (no Docker socket)

The socket mount above is acceptable only on your own workstation (personal profile). For a team, add
`deploy/compose/compose.labhost.yaml` on the control host (no socket, no in-process worker,
`ROLLOUTLAB_PROFILE=team`) and run `deploy/compose/compose.labhost-worker.yaml` on a dedicated Linux
lab host, where the worker drives the host's Docker Engine over tcp with mutual TLS (rootless Docker
supported). In the team profile `serve`, `worker` and `doctor` refuse any local socket. Step by step:
[lab-host.md](lab-host.md). Secrets and their rotation: [secrets.md](secrets.md).

## Team: Helm

```bash
kubectl create secret generic rolloutlab-metadata --from-literal=DATABASE_URL=postgresql://...
helm upgrade --install rolloutlab deploy/helm/rolloutlab -n rolloutlab --create-namespace
```

* API (with PDB and default-deny NetworkPolicy), workers, web, optional RehearsalRun operator with a
  namespaced Role (RehearsalRuns read, status patch only).
* `worker.labMode` is `model-only` (default: no lab, verdict `MODEL_ONLY` at best) or `kube`
  (RL-FR-35); any other value fails the install. With `kube` the workers rehearse in their own
  cluster: every lab is a namespace `rl-<hash>` with restricted Pod Security enforced, a
  default-deny NetworkPolicy plus a lab-network policy that connects only the lab's pods and the
  worker pods, a ResourceQuota, read-only root filesystems and memory-backed size-capped writable
  paths (the same paths as the Docker lab), no service account token and no egress beyond cluster
  DNS. Lab pods run images by content ID with `imagePullPolicy: Never` (`worker.kube.pullPolicy`),
  so images must already be on the lab nodes. The worker uses its own service account
  `rolloutlab-worker`: cluster-wide it may only get, list, create and delete namespaces and bind the
  lab-runner ClusterRole; it receives pod, exec, log, service, quota and NetworkPolicy rights only
  through the RoleBinding it creates in each lab namespace. A ValidatingAdmissionPolicy denies this
  account any namespace that is not `rl-*` with restricted Pod Security and any other RoleBinding.
  `worker.kube.apiServerCIDRs` (required) opens worker egress to the API server endpoints only;
  `worker.kube.labNodeSelector` keeps lab pods on dedicated lab nodes (see *Dedicated lab nodes*
  below); `worker.kube.imageUsers`
  sets the numeric user per infrastructure image (default 999:999). Use a dedicated lab cluster or
  lab nodes, never a production cluster. Delay faults use the lab delay proxy (ADR 0007) as a
  restricted pod running `rolloutlab-labproxy` from the RolloutLab image (`ROLLOUTLAB_KUBE_PROXY_IMAGE`,
  set by the chart); stall faults are `UNSUPPORTED` on the kube lab (the Kubernetes API cannot pause a
  pod); timeouts (partition) and kills are supported.
* Dedicated lab nodes (specification sections 11 and 13: a Kubernetes namespace alone is not a
  security boundary). Label and taint a pool of sandbox nodes
  (`kubectl label node <n> rolloutlab.io/lab=true`, `kubectl taint node <n> rolloutlab.io/lab=true:NoSchedule`)
  and set `worker.kube.labNodeSelector`, `worker.kube.labTolerations` (a key is required) and
  `worker.kube.requireDedicatedNodes: true` (`deploy/kind/values-lab-nodes.yaml` is the kind
  example). Every lab, delay proxy and migration runner pod then carries the selector and
  tolerations; the worker refuses a lab before creating anything when no node carries the labels,
  when a labelled node is not tainted for the lab, or when no lab node is Ready, and refuses a lab pod
  the scheduler bound elsewhere. Refusals are recorded as infrastructure errors (`INFRA_ERROR`), never
  as a pass. `worker.kube.keepControlPlaneOffLabNodes` (default true) gives the API, worker,
  operator and web pods a required anti-affinity to the lab nodes. The worker reads nodes (get, list)
  and the kubelet heartbeat leases in `kube-node-lease` (get) to check lab nodes and detect a lost
  lab node: lab pods tolerate a lost node for 30 s, an exec into a pod whose node is not Ready ends,
  and a failed run on a lost node is `INFRA_ERROR`. After the node returns, `rolloutlab retry
  <campaign>` re-runs an `INFRA_ERROR` campaign as a new attempt with the same inputs.
* TLS: `api.tls.secretName` names a `kubernetes.io/tls` Secret; the API then serves HTTPS itself
  (`--tls-cert/--tls-key`, HTTPS probes). The in-cluster web UI and operator then use
  `https://rolloutlab-api:8480` and trust the CA in key `api.tls.caKey` of that Secret (default
  `ca.crt`, as cert-manager writes it; use `tls.crt` for a self-signed certificate). The certificate
  must include the DNS name `rolloutlab-api`. Empty means `--plaintext-behind-proxy`: terminate TLS at
  the ingress; in-cluster clients use `http://rolloutlab-api:8480`. `operator.serverURL` overrides the
  operator's target (empty = the in-cluster API; an external HTTPS URL uses the image's system CAs).
* Multiple API/worker pods on different nodes need a `ReadWriteMany` volume
  (`persistence.accessMode`) for the shared CAS and signing key.
* Disruptions and spread (specification 17.4): the API has a PodDisruptionBudget (`minAvailable: 1`);
  with `worker.replicas` or `web.replicas` above 1 the workers and the web UI get one with
  `maxUnavailable: 1`, so a node drain evicts one pod at a time. Replicas of every component spread
  over nodes (`topologySpread`: `kubernetes.io/hostname`, `ScheduleAnyway` by default; set
  `whenUnsatisfiable: DoNotSchedule` to require it). Graceful shutdown (`gracefulShutdown`): a 5 s
  preStop pause on the API and web pods (Kubernetes 1.30 or newer), grace periods of 30 s (API, web)
  and 90 s (workers, which release their campaign lease on SIGTERM).
* Load shedding: `loadShedding.maxInFlightRequests` and `loadShedding.maxQueuedGlobal` set the API's
  concurrent request bound and the global campaign backlog (503 with `Retry-After` beyond them, see
  docs/guides/operations.md *Backpressure*); out-of-range values fail the install.
* OIDC: `api.oidc.issuer`, `api.oidc.clientId`. When the issuer is set, an extra NetworkPolicy lets
  the API pods reach `api.oidc.egressCIDRs` on 443 for discovery and JWKS; otherwise egress is DNS
  and PostgreSQL only. `egressCIDRs` defaults to empty and must list your IdP's address ranges when
  the issuer is set: the chart fails to render without it, and rejects `0.0.0.0/0` and `::/0`.

## Local Kubernetes: kind

`deploy/kind/up.sh` creates `kind-rolloutlab`, loads the images and installs the chart. The
RehearsalRun operator needs a project service token from the running API, so it is installed only
when `ROLLOUTLAB_OPERATOR_TOKEN` is set (the script stores it in the `rolloutlab-operator-token`
Secret): run the script once, create a project and a token (`POST /v1/projects/{p}/tokens`), then
run it again with the token. Only contexts named `kind-rolloutlab*` are accepted as lab contexts.

`scripts/dev/kind-e2e.sh` (CI job `kind-e2e`) is the end-to-end check of this profile: it creates a
disposable cluster `kind-rolloutlab-e2e`, loads the images, runs the kind admission and lab tests
(`internal/lab/kind_test.go`), installs the chart with `worker.labMode: kube`, a TLS secret and the
operator, server-side admits the OIDC egress policy, rehearses the warehouse example through the
worker's kube lab and fails unless the verdict is `TESTED_PASS`; the cluster is deleted afterwards
(`ROLLOUTLAB_KIND_KEEP=1` keeps it).

## Configuration

| Variable | Meaning |
|---|---|
| `ROLLOUTLAB_HOME` | data dir (state, CAS, signing key, plugins, bootstrap token) |
| `ROLLOUTLAB_DATABASE_URL` / `_FILE` | PostgreSQL metadata DSN (file variant for mounted secrets) |
| `ROLLOUTLAB_CAS_S3_ENDPOINT` | S3-compatible CAS instead of `$ROLLOUTLAB_HOME/cas`: `host:port` (TLS) or `http(s)://host:port`; with it `_BUCKET`, `_ACCESS_KEY`/`_ACCESS_KEY_FILE`, `_SECRET_KEY`/`_SECRET_KEY_FILE` are required, `_REGION`, `_KEY_PREFIX` and `_CREATE_BUCKET=1` are optional. A partial configuration or an unreachable store fails start-up; `doctor` shows the backend |
| `ROLLOUTLAB_PITR_S3_*` | the same variables for `rolloutlab-walarchive` (WAL archive of the metadata server); `ROLLOUTLAB_PITR_SPOOL` is its staging directory |
| `ROLLOUTLAB_REGISTRY_ROOTS` | colon-separated directories projects may import from |
| `ROLLOUTLAB_PLANNER` | path to `rolloutlab-planner` |
| `ROLLOUTLAB_MAX_SOURCE_FILE_BYTES` | analysis hard cap per file under a project's `sourcePaths` (default 67108864 = 64 MiB, at most 1 GiB); a larger file is digested but reported as an unknown, never analysed |
| `ROLLOUTLAB_MAX_SOURCE_TREE_BYTES` | total bytes of one source tree (default 268435456 = 256 MiB, at least the file cap); a larger tree is refused with `RESOURCE_LIMIT` |
| `ROLLOUTLAB_MAX_SOURCE_RELEASE_BYTES` | total analysed source bytes of one release, all services and versions, distinct files counted once (default 134217728 = 128 MiB, at least the file cap, at most 4 GiB); more is refused with `RESOURCE_LIMIT`. Signed bundles hold at most 64 MiB per entry and 512 MiB uncompressed; a bundle above those limits is refused at export with `RESOURCE_LIMIT` |
| `ROLLOUTLAB_TRUSTED_KEYS` | additional bundle signers: full fingerprints `ed25519:<64 hex>` (the `keyId` shown by `inspect`, `export`, the API and MCP) or base64 ed25519 public keys; legacy 16-hex short ids are refused at startup |
| `ROLLOUTLAB_NO_LAB` | `1` = model-only |
| `ROLLOUTLAB_LAB_MODE` | `docker` (default) or `kube` (in-cluster lab of the worker pod; a kube lab that cannot be built fails start-up) |
| `ROLLOUTLAB_KUBE_WORKER_NAMESPACE`, `ROLLOUTLAB_KUBE_WORKER_LABELS` | worker pods admitted into lab namespaces (default: own namespace, `app.kubernetes.io/name=rolloutlab-worker`) |
| `ROLLOUTLAB_KUBE_RUNNER_ROLE`, `ROLLOUTLAB_KUBE_RUNNER_SERVICE_ACCOUNT` | ClusterRole bound to `namespace/name` in every lab namespace |
| `ROLLOUTLAB_KUBE_IMAGE_USERS` | `image=uid:gid,...` numeric user per image (repository, reference or digest); infrastructure default 999:999 |
| `ROLLOUTLAB_KUBE_PROXY_IMAGE`, `ROLLOUTLAB_KUBE_PROXY_COMMAND` | image and absolute path of the delay proxy (default command `/usr/local/bin/rolloutlab-labproxy`); no image: delay faults `UNSUPPORTED` |
| `ROLLOUTLAB_KUBE_PULL_POLICY`, `ROLLOUTLAB_KUBE_NODE_SELECTOR` | `Never` (default) or `IfNotPresent`; `k=v,...` labels of lab nodes |
| `ROLLOUTLAB_MAX_QUEUED_PER_PROJECT` | campaigns of one project waiting for a worker (default 20, at most 500); beyond it 429 `RESOURCE_LIMIT` |
| `ROLLOUTLAB_MAX_QUEUED_GLOBAL` | campaigns of all projects waiting for a worker (default 200, at most 10000); beyond it 503 `RESOURCE_LIMIT` (scope server) |
| `ROLLOUTLAB_MAX_INFLIGHT_REQUESTS` | requests one API process serves at once (default 256, at most 65536); beyond it 503 with `Retry-After`; `/healthz` and SSE event streams exempt |
| `ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS` | seconds an admitted request may take to send its body (default 120, at most 3600); a slower body is cut off and frees its slot; raise for large bundle imports over slow links |
| `ROLLOUTLAB_OIDC_ISSUER`, `ROLLOUTLAB_OIDC_CLIENT_ID` | OIDC sign-in |
| `ROLLOUTLAB_SERVER`, `ROLLOUTLAB_TOKEN_FILE`, `ROLLOUTLAB_TOKEN` | remote CLI (`--server`, `--token-file`; the token file is preferred, `--token` is deprecated because the process list shows it) and the operator (token file) |
| `ROLLOUTLAB_PROFILE` | `personal` (default) or `team`: the team profile refuses any local Docker socket and runtime-plugin sockets ([lab-host.md](lab-host.md)) |
| `DOCKER_HOST`, `DOCKER_TLS_VERIFY`, `DOCKER_CERT_PATH` | lab engine: `unix://` socket (personal profile) or `tcp://host:2376` with mutual TLS; plain tcp is refused |
| `ROLLOUTLAB_LAB_TLS_CA_FILE`, `_CERT_FILE`, `_KEY_FILE` | lab engine CA, client certificate and key as individual secret files |
| `ROLLOUTLAB_SIGNING_KEY_FILE`, `ROLLOUTLAB_SIGNING_RETIRED_KEYS_FILE` | bundle signing key from a secret mount (never created) and the retired keys that still verify ([secrets.md](secrets.md)) |
| `DOCKER_GID` | Compose only: group owning the Docker socket inside containers |
| `ROLLOUTLAB_WEBHOOK_SECRET_*` | webhook secrets referenced by integrations; each also reads `_FILE` and, while rotating, `_PREVIOUS`/`_PREVIOUS_FILE` until `_PREVIOUS_UNTIL` |

## Signing key and data directory permissions

`$ROLLOUTLAB_HOME/signing.key` holds the ed25519 bundle signing seed. It is created with mode
`0600` (atomically, via a hard link from a temporary file; on filesystems without hard links key
creation falls back to an exclusive create). On POSIX hosts start-up fails with `POLICY_DENIED`
when the existing key has any group or other permission bits. Therefore:

* Helm/Kubernetes: do not set the pod `securityContext.fsGroup` on the data PVC (it adds group bits).
* Docker: do not bind-mount `ROLLOUTLAB_HOME` from a filesystem that adds group or other bits.
* A key from a secret manager (`ROLLOUTLAB_SIGNING_KEY_FILE`) is never created; it may be
  group-readable (Kubernetes Secret `defaultMode: 0440` with the pod `fsGroup`, which the chart sets
  with `secrets.signingKey.secretName`) but not readable by other users.
* `rolloutlab keys rotate` retires the key and creates a new one; retired keys keep verifying
  their bundles ([secrets.md](secrets.md)).
  Docker Desktop bind mounts from the host show `0777`; use a named volume instead.
* On Windows the key file ACL is **not** checked (only the POSIX mode is); protect the data dir
  with filesystem ACLs yourself.

An unreadable `ROLLOUTLAB_DATABASE_URL_FILE` and a truncated or malformed trusted key fail start-up
loudly instead of falling back to the memory store or ignoring the key.
