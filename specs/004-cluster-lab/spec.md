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
  its delay faults are `UNSUPPORTED` with the reason. Stall faults (pause) are `UNSUPPORTED` on Kubernetes
  (no pause in the API), never skipped.
- A MySQL lab database gets its own data directory and the MySQL readiness probes.
- An in-lab name that is not a DNS-1035 service name is served under a derived name and reported `UNKNOWN`.
- The worker service account cannot create a namespace outside `rl-*` or without restricted Pod
  Security, nor bind any other role (admission policy); cluster-wide it holds no pod or exec rights.
- The Helm chart refuses `worker.labMode: kube` without `worker.kube.apiServerCIDRs` or with 0.0.0.0/0.

## Non-goals

- Dedicated (non-kind) cluster certification; node loss drills (RL-T-29 gap).
- Pausing pods (stall); discovering image VOLUMEs through the Kubernetes API; migration runners
  (Alembic, Flyway) in the kube lab.
- OIDC sign-in against a real IdP in the kind run (only the egress policy is admitted).
