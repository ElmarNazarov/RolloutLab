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
  VOLUMEs (Docker reads them from the image; kube uses the known infrastructure data directories),
  role runtime dirs and the scratch dirs `/tmp`, `/var/tmp`, `/run`, `/var/cache`; all memory-backed and
  size-capped (kube: `emptyDir` medium Memory with `sizeLimit`).
- D8: per-image users are server-side configuration keyed by repository, reference or digest. The lab
  manifest carries the declared image name (`imageRef`) only to select that configuration; the digest
  is what runs.
- D9: Kubernetes has no pause: stall faults are `UNSUPPORTED` on the kube lab (RL-FR-19), never a no-op.
  Delay faults reuse the lab delay proxy (ADR 0007): a proxy pod running `rolloutlab-labproxy` from the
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
