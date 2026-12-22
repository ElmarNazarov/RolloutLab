# 004 Cluster lab (RL-FR-35, RL-FR-11, RL-FR-19, RL-T-29, RL-NFR-10, RL-NFR-12)

## Scenarios

1. **In-cluster rehearsal.** A Helm install with `worker.labMode: kube` rehearses in its own cluster.
   Every lab is a namespace `rl-<hash of lab ID>` with restricted Pod Security enforced, a default-deny
   NetworkPolicy, a lab-network policy (only the lab's pods and the worker pods), a ResourceQuota and
   the same infrastructure and application services as the Docker lab. Infrastructure is ready only
   when it answers (`pg_isready` and a query; engine probes). A warehouse rehearsal through the kube
   lab can end `TESTED_PASS`.
2. **Teardown.** `Down` deletes the lab namespace; the reaper deletes namespaces of finished campaigns
   and expired leases and keeps active ones.
3. **Kind end-to-end.** `scripts/dev/kind-e2e.sh` (CI job `kind-e2e`, `ubuntu-latest`) creates a kind
   cluster, loads the images, applies the rendered lab objects to the real API server (restricted
   admission), installs the chart with TLS and the operator, admits the OIDC egress policy server-side
   and asserts `TESTED_PASS` for the warehouse rehearsal through the worker's kube lab.
4. **Per-image users.** Infrastructure runs as the numeric user configured per image
   (`ROLLOUTLAB_KUBE_IMAGE_USERS`, Helm `worker.kube.imageUsers`); default 999:999.
5. **Writable paths.** Docker and kube labs give a container the same writable paths and size caps
   (one definition, `writablePaths`).
6. **Image VOLUMEs from the pin.** `rolloutlab release pin` records every pinned image's VOLUME paths
   and whether the image ships content there (`rolloutlab.lock.json` `volumes`); the kube lab, which
   cannot read image configuration, makes them size-capped writable directories like the Docker lab
   and reports shipped content as `UNKNOWN`.
7. **Faults through the proxy pod.** Delay faults add latency in the target's delay proxy pod; stall
   faults switch that proxy to mode `stall` (every forwarded chunk held, both directions, new
   connections included) and back to `forward`; traces record modes `proxy-latency` and
   `proxy-stall`.
8. **Kind fault rehearsal.** `kind-e2e.sh` also runs the kind lab tests for Kafka, Memcached, proxy
   delay, proxy stall, partition enforcement and pinned VOLUMEs, and rehearses the warehouse with an
   apache/kafka broker, Memcached and delay and stall faults on the API
   (`deploy/kind/rehearsal-faults`), requiring `TESTED_PASS`, both proxy modes in the traces and at
   least one proxy pod.
9. **Dedicated lab nodes.** Helm `worker.kube.labNodeSelector`, `labTolerations` and
   `requireDedicatedNodes` keep every lab pod (lab, delay proxy and migration runner pods) on a pool
   of labelled and tainted sandbox nodes (`rolloutlab.io/lab=true`, taint `rolloutlab.io/lab=true:NoSchedule`);
   API, worker, operator and web pods get a required anti-affinity to those nodes
   (`keepControlPlaneOffLabNodes`). The kind cluster (`deploy/kind/kind-config.yaml`) has a control
   plane, one such lab node and one general worker; `kind-e2e.sh` fails unless every lab pod of the
   kind tests and rehearsals ran on the lab node and no control-plane pod did.
10. **Node loss (RL-T-29).** Lab pods tolerate a lost node for only 30 s; an exec into a pod whose node
    is not Ready ends as an infrastructure error; when a trace did not pass, the session checks the
    lab (pods gone, stopped or on a node that is not Ready, kubelet heartbeat lease stale for 40 s) and
    records the loss as an infrastructure error, so a failure caused by a lost node is `INFRA_ERROR`,
    never a finding or a pass. `kind-e2e.sh` stops the lab node container mid-campaign, requires a
    non-pass outcome naming the lost node and no live lease, restarts the node, requires the lab
    namespaces to be cleaned up and `rolloutlab retry` of the campaign to end `TESTED_PASS`.
11. **Restore drill on kind.** `kind-e2e.sh` backs up the metadata database (`pg_dump -Fc`) and the
    state volume (CAS, signing key), deletes the database and empties the volume, restores both,
    restarts the control plane and requires the campaigns, verdicts, matrix and bundle to be identical
    and the pre-disaster bundle to be valid and trusted.

## Deny and edge cases

- An unknown `ROLLOUTLAB_LAB_MODE`, a kube lab that cannot be built, a root (uid 0) image user, a
  malformed runner service account or a pull policy other than Never/IfNotPresent fail start-up; never
  a silent fallback to Docker or model-only.
- The runtime creates, changes and deletes objects only in namespaces it created (`rl-*` with the lab
  label); a foreign namespace with the lab's name is never touched (`CONFLICT`); a live lease is never
  removed (`CONFLICT`); an expired one is replaced.
- Unpinned images are refused; pods run images by content ID with pull policy Never by default.
- A pod that cannot start (`ErrImageNeverPull`, crash, exit) fails `Up` with the reason and the lab is
  removed; infrastructure that never answers is `INCONCLUSIVE`.
- Delay faults run through the lab delay proxy (ADR 0007) as a restricted pod that holds the target's
  in-lab names; without a proxy image, or with a proxy that never listens, the target runs unproxied and
  its delay faults are `UNSUPPORTED` with the reason. Kubernetes has no pause: stall targets get the same
  proxy pod and a stall holds all traffic in it; a stall target without a proxy (no port, no proxy image,
  proxy not ready) is `UNSUPPORTED` with the reason, never skipped, and a proxy that refuses the mode
  is an error, never reported as stalled. Unlike a pause, the target's own processes and outbound
  traffic keep running (trace mode `proxy-stall`, not `pause`).
- An application image whose VOLUMEs were not recorded with its pin keeps those paths read-only and the
  lab notes it `UNKNOWN`; a recorded path that is not a clean absolute path (or lies under `/proc`,
  `/sys`, `/dev`) is refused when the registry or the manifest is loaded.
- Kubernetes volumes take no mount options, so lab directories are not `noexec` as on the Docker lab;
  compensating controls are a read-only root filesystem, a non-root user, all capabilities dropped, no
  privilege escalation, RuntimeDefault seccomp and restricted Pod Security enforced (gap kept).
- A MySQL lab database gets its own data directory and the MySQL readiness probes.
- An in-lab name that is not a DNS-1035 service name is served under a derived name and reported `UNKNOWN`.
- The worker service account cannot create a namespace outside `rl-*` or without restricted Pod
  Security, nor bind any other role (admission policy); cluster-wide it holds no pod or exec rights.
- The Helm chart refuses `worker.labMode: kube` without `worker.kube.apiServerCIDRs` or with 0.0.0.0/0.
- A Kubernetes namespace alone is not a security boundary (specification section 11). With
  `requireDedicatedNodes` the runner refuses a lab before creating anything (`UNSUPPORTED`) when no
  node carries the lab labels, when a labelled node has no NoSchedule/NoExecute taint the lab tolerates
  (other workloads could share it), or when the selector or tolerations are not configured; it is
  `INCONCLUSIVE` when no dedicated node is Ready. A lab pod the scheduler binds to any other node is
  refused and removed and the lab torn down. Each refusal is an infrastructure outcome of the run, never
  a pass. The chart refuses `requireDedicatedNodes` without selector and tolerations and a toleration
  without a key (it would tolerate every taint).

## Non-goals

- Dedicated (non-kind) cluster certification: placement, node loss and restore are proved on a
  multi-node kind cluster only (RL-T-29 gap for a real cluster: other CNIs, cloud node pools, real node
  failure modes and production-sized restores).
- Pausing pods (stall goes through the proxy instead); discovering image VOLUMEs through the Kubernetes
  API (they come from the pin); `noexec` lab volumes; migration runners (Alembic, Flyway) in the kube
  lab.
- OIDC sign-in against a real IdP in the kind run (only the egress policy is admitted).
