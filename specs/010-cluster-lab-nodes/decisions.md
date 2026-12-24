# Decisions — 010 Dedicated lab nodes, node loss and retry

- D1 (reversible): dedicated lab nodes are expressed with a node selector plus a NoSchedule taint
  (`rolloutlab.io/lab=true`) and matching tolerations, so general workloads stay off lab nodes and
  lab pods stay on them; control-plane pods get a required anti-affinity to lab nodes.
- D2 (reversible): `requireDedicatedNodes` is checked before any lab object is created, so a
  refusal leaves nothing to clean up.
- D3 (reversible): lost-node tolerations are short (30 s) and the kubelet heartbeat lease is
  treated as stale after 40 s, so a lost node is detected within a campaign step.
- D4 (reversible): a lost lab is an infrastructure error, not a finding; recovery is a new attempt
  through `rolloutlab retry`, not an in-place resume of the lab.
- D5: kube lab on the worker's cluster with the operator outside controller-runtime
  ([ADR 0009](../../docs/adr/0009-operator-without-controller-runtime.md),
  [RFC 0004](../../docs/rfcs/0004-operator-without-controller-runtime.md)); campaign attempts
  and leases follow
  [ADR 0003](../../docs/adr/0003-durable-campaigns-without-workflow-engine.md) and
  [RFC 0001](../../docs/rfcs/0001-durable-campaigns-instead-of-temporal.md).
- D6 (awaiting owner): a dedicated non-kind cluster for the drills needs owner-provided
  infrastructure.
- D0 (ADR 0010): this folder uses the local Spec Kit templates
  ([ADR 0010](../../docs/adr/0010-local-spec-kit-templates.md)) and was backfilled after delivery.
