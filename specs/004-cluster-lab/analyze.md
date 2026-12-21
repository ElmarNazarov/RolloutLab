# Analyze

- IDs used: RL-FR-35, RL-FR-11, RL-FR-12, RL-FR-16, RL-FR-17, RL-FR-19, RL-FR-34, RL-T-29, RL-NFR-10, RL-NFR-12, SD-06; all exist in
  requirements.yaml. Only RL-FR-35 is changed in traceability.yaml.
- Every test named in tasks.md exists with that exact name and is declared under RL-FR-35.
- Conflict check: the Docker lab keeps its behaviour; the writable-path refactor produces the same mounts
  (existing Docker isolation tests unchanged and green). The lab manifest gains an optional `imageRef`.
- Resolved: worker reachability (lab-network ingress from the worker namespace, worker egress to lab namespaces
  and the API server only); RBAC propagation delay after the RoleBinding (Forbidden retried briefly).
- Open assumptions (unverified until `kind-e2e` runs): containerd resolves `sha256:` image IDs with pull policy
  Never; kind's network policy implementation enforces the lab policies; the operator becomes ready with the
  TLS CA and a project token; the warehouse rehearsal reaches TESTED_PASS within the job timeout.
- Known limits: stall on kube holds traffic in the proxy pod instead of pausing the target (its processes
  and outbound traffic keep running; trace mode proxy-stall); application image VOLUMEs are writable only
  when recorded with the pin (otherwise read-only and noted UNKNOWN); kube lab volumes are not noexec;
  dedicated clusters are not certified.
- Open assumptions of the fault additions (unverified until `kind-e2e` runs them): `crictl inspecti`
  exposes the image configuration under `.info.imageSpec.config`; the memcached image ships busybox `nc`;
  the apache/kafka image VOLUMEs ship no content (otherwise the fault rehearsal is not TESTED_PASS, by
  design); kindnet enforces the lab network policies.
