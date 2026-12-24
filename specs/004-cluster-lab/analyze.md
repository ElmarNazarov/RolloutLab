# Analyze

- IDs used: RL-FR-35, RL-FR-11, RL-FR-12, RL-FR-16, RL-FR-17, RL-FR-19, RL-FR-34, RL-T-29, RL-NFR-10, RL-NFR-12, SD-06; all exist in
  the requirement index (specs/revision-manifest.json). RL-FR-35 is changed in traceability.yaml; PR #21 also changed RL-T-29 (lost lab pods, drills).
- Every test named in tasks.md exists with that exact name and is declared under RL-FR-35, except the lost-pod and
  retry tests of T-004-24, which are declared under RL-T-29.
- Conflict check: the Docker lab keeps its behaviour; the writable-path refactor produces the same mounts
  (existing Docker isolation tests unchanged and green). The lab manifest gains an optional `imageRef`.
- Resolved: worker reachability (lab-network ingress from the worker namespace, worker egress to lab namespaces
  and the API server only); RBAC propagation delay after the RoleBinding (Forbidden retried briefly).
- Former open assumptions, confirmed by `kind-e2e` CI run 50897021034 (TESTED_PASS): containerd resolves `sha256:` image IDs with pull policy
  Never; kind's network policy implementation enforces the lab policies; the operator becomes ready with the
  TLS CA and a project token; the warehouse rehearsal reaches TESTED_PASS within the job timeout.
- Known limits: stall on kube holds traffic in the proxy pod instead of pausing the target (its processes
  and outbound traffic keep running; trace mode proxy-stall); application image VOLUMEs are writable only
  when recorded with the pin (otherwise read-only and noted UNKNOWN); kube lab volumes are not noexec;
  dedicated clusters are not certified (open task T-004-27).
- Dedicated lab nodes, lost-node detection, retry and the multi-node kind drills (PR #21, evidence CI run
  51106270368 recorded in PR #31) are detailed in 010-cluster-lab-nodes.
- Fault additions on kind: confirmed in CI that `crictl inspecti` exposes `.info.imageSpec.config.Volumes`,
  `ctr images mount` probes shipped content on the node (the apache/kafka and postgres VOLUMEs ship none),
  the memcached image ships busybox `nc`, Kafka stores and serves a record and pinned VOLUMEs are writable.
  The proxy check must address the memcached service by its namespace-qualified name: the bare name is
  the pod's own hostname in /etc/hosts and bypassed the proxy (latency not observed). Delay, stall,
  partition enforcement by kindnet and the fault rehearsal (TESTED_PASS) then passed in CI run 50917809106.