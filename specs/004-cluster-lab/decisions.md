# Decisions

- D1 (D1-level, reversible): client-go v0.38 is the Kubernetes client. Exec needs the pods/exec
  streaming protocols (WebSocket with SPDY fallback), which a hand-written REST client would have to
  reimplement; unit tests use client-go fake clients.
- D2: the lab target is the worker pod's own cluster (in-cluster service account), only with the
  explicit opt-in `worker.labMode: kube`. Out-of-cluster use is limited to kind lab contexts
  (`ValidateKubeContext`: `kind-rolloutlab[-name]`, loopback API server), used by the kind tests.
- D3: least privilege by two roles. Cluster-wide the worker may only manage namespaces and bind the
  lab-runner ClusterRole; pod, exec, log, service, quota and NetworkPolicy rights come from a
  RoleBinding the runner creates inside each lab namespace. A ValidatingAdmissionPolicy confines
  namespace writes to `rl-*` with restricted Pod Security and RoleBindings to the lab-runner role for
  the worker's own account. The runtime additionally refuses any object outside `rl-*`.
- D4: partition is a label flip (`io.rolloutlab.net`): a namespace default-deny policy selects every
  pod, the lab-network policy only pods with `on`. NetworkPolicies are additive, so a deny policy
  added on top could not remove the lab-network allowance.
- D5: services are headless (DNS answers with pod IPs): no port is required and partitions act on pod
  traffic directly. The worker addresses pods by IP (unique across labs).
- D6: images run by content ID with `imagePullPolicy: Never` by default: containerd resolves a
  `sha256:` image ID locally only, so the pinned content is what starts; the kind script pins from the
  lab node's image store. `IfNotPresent` is the only other accepted policy.
- D7: one definition of writable paths (`writablePaths`) for both runtimes: declared paths, image
  VOLUMEs (Docker reads them from the image; kube uses the known infrastructure data directories and,
  since D18, the VOLUME paths recorded with the pin),
  role runtime dirs and the scratch dirs `/tmp`, `/var/tmp`, `/run`, `/var/cache`; all memory-backed and
  size-capped (kube: `emptyDir` medium Memory with `sizeLimit`).
- D8: per-image users are server-side configuration keyed by repository, reference or digest. The lab
  manifest carries the declared image name (`imageRef`) only to select that configuration; the digest
  is what runs.
- D9: Kubernetes has no pause: stall faults were first `UNSUPPORTED` on the kube lab (RL-FR-19); D17
  replaces that with a stall in the proxy pod. Delay faults reuse the lab delay proxy (ADR 0007): a proxy pod running `rolloutlab-labproxy` from the
  RolloutLab image (no image build in the cluster), restricted, user 65534, only `/run` writable, holding
  the target's name labels; the target pod carries none of them and the proxy forwards to its pod IP.
  Latency is set by a fixed-argv exec of the proxy binary. The worker drives a proxied replica through
  the proxy (Instance.Proxy.Host), like the Docker lab.
- D12: CI kind loads: a pulled multi-platform image is rebuilt FROM itself before `kind load` (kind's
  all-platform import refuses an index whose other platforms have no local content).
- D13: golang.org/x/net v0.64.0 (GO-2026-7051 is reachable through the pods/exec client).
- D10: the kind end-to-end rehearses through `kubectl exec` into the chart's worker pod with a private
  file store, so the in-pod worker process never claims that campaign; the lab runs with the worker's
  service account, network policy and RBAC exactly as for queued campaigns.
- D11: RL-FR-35 stays `partial` until the `kind-e2e` job has run green; the kind tests are not run on
  shared development machines.
- D14: lab pods set limits (the Docker lab's caps) and small requests (50m CPU, a quarter of the
  memory limit, at least 16 MiB). Requests equal to the limits made the scheduler reserve the summed
  limits of a lab (a 2-CPU database and 1-CPU replicas), so a second replica stayed Pending on a
  4-CPU node and the rehearsal ended `INFRA_ERROR`. A pod that does not run in time is still
  `INCONCLUSIVE`; the error now carries the scheduler condition and the container waiting reason.
- D16: campaign results carry `labRuntime` (the `Name()` of the runtime that ran the rehearsals;
  absent when no lab ran); before, only the evidence bundle's environment named it. The kind end-to-end
  requires `labRuntime == kube` and watches lab namespaces, failing unless at least one `rl-*`
  namespace was created during the rehearsal and none is left afterwards.
- D15: Kafka and Memcached infrastructure run in the kube lab with the Docker lab's settings: the
  apache/kafka broker as its own user 1000:1000 (`fsGroup` owns its memory volumes, the counterpart of
  the Docker tmpfs owner), with the image VOLUMEs (`/var/lib/kafka/data`, `/etc/kafka/secrets`,
  `/mnt/shared/config`), configuration, log and native-codec dirs writable; readiness is the broker CLI
  with a small heap through `env` (pod exec carries no environment), still a fixed argv. Kubernetes
  volumes have no mount options, so the Docker lab's `noexec` on tmpfs other than the native-codec
  dir is not reproduced in the kube lab (the root filesystem stays read-only). Memcached gets no Redis
  data path and is ready once running, as in the Docker lab. gRPC-only services need nothing
  runtime-specific: their grpc.health.v1 readiness is probed by the worker on the instance address,
  which is the pod IP on the kube lab.
- D17: stall on the kube lab goes through the delay proxy pod (ADR 0007): runtimes declare
  `StallsThroughProxy`; on such a runtime stall targets get a proxy pod like delay targets, and
  Freeze/Thaw exec `rolloutlab-labproxy mode stall|forward` (fixed argv; the proxy acknowledges the
  exact state before the exec returns). In mode stall the proxy holds every chunk of every connection,
  both directions, including connections opened during the stall, and releases them in order. This
  is not a pause: the target's processes and outbound traffic keep running, so traces record mode
  `proxy-stall` and the Docker lab keeps pausing (mode `pause`). Campaign runtime wrappers expose the
  wrapped runtime (`Unwrap`) so the rehearsal sees the mode.
- D18: image VOLUMEs come from the pin. `rolloutlab release pin` records, per image, the VOLUME paths of
  the image configuration and whether the image ships content under each (probe container created,
  never started, no network), as `volumes` in `rolloutlab.lock.json`; the lock is part of the release
  snapshot. The rehearsal attaches them to containers running exactly the pinned digest. The kind
  script reads the paths from the node's containerd image metadata (`crictl inspecti`) and probes
  shipped content by mounting the node's own image read-only (`ctr images mount`); a first version
  compared the local Docker image ID with the node's, which differ under Docker's containerd image
  store (manifest digest versus config digest), and failed. Paths must be clean,
  absolute, not `/` and not under `/proc`, `/sys`, `/dev` (at most 64 per image). An application
  image without recorded volumes is noted `UNKNOWN` on the kube lab.
- D19: `noexec` is not enforceable on Kubernetes lab volumes: `emptyDir` takes no mount options, and
  neither Pod Security nor a ValidatingAdmissionPolicy can set mount flags. Compensating controls:
  read-only root filesystem, non-root user, all capabilities dropped, no privilege escalation,
  RuntimeDefault seccomp, restricted Pod Security enforced, no service account token. The gap is kept
  in traceability.
- D20: a dedicated (non-kind) cluster stays a gap. The kind job proves admission (restricted Pod
  Security, the lab-scope admission policy), lab RBAC, pod exec, network policy enforcement of
  partitions (TestKindLabFaultsKafkaMemcached), proxy pods and the full rehearsal path on a real API
  server, kubelet and containerd; it does not prove other CNIs, multi-node placement on real nodes,
  registry pulls (IfNotPresent) or node loss. Later, PR #21 made the kind cluster multi-node and added
  placement, node-loss and restore drills on kind (010-cluster-lab-nodes); a real dedicated cluster stays a gap.
