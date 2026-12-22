# RFC 0001: Durable campaigns on the metadata store instead of Temporal

- Requirements affected: RL-NFR-09, RL-NFR-10, RL-FR-24, RL-FR-26, RL-FR-27, SD-10
- Status: Proposed (awaiting owner decision; nothing in the Master changes until the owner approves, SD-01, SD-10, Master §16)
- Related ADR: [ADR 0003](../adr/0003-durable-campaigns-without-workflow-engine.md)
- Date: 2026-12-22

## Context

Master §6 names "Temporal SDK Go for durable jobs + PostgreSQL metadata". The implementation runs
campaigns as a persisted state machine in `internal/campaign` (leases, idempotent logical steps,
event log, idempotency keys) stored in PostgreSQL (team profile) or a JSON-backed store (personal
profile). ADR 0003 records the decision; the Master text was not changed. Under SD-10 and §16.1 a
deviation from the Master needs an RFC and an explicit owner decision.

## Master text affected

- §6, paragraph "Use modular monorepo …", sentence "Temporal SDK Go for durable jobs + PostgreSQL
  metadata, CAS local/S3."
- §6, architecture diagram: node `T[Temporal workflow]`.
- §15, stage 0 deliverables: "graph+SMT/Temporal/launcher/cancel spike".
- §15, stage 13: "Temporal campaign".

## Proposed Master change

```diff
-… no autonomous shell. Temporal SDK Go for durable jobs + PostgreSQL metadata, CAS local/S3. …
+… no autonomous shell. Durable campaign jobs as a persisted state machine in the control plane
+(leases, idempotent logical steps, event log, idempotency keys) on PostgreSQL metadata (team) or a
+local file-backed store (personal); a workflow engine such as Temporal may replace it by ADR when
+measured multi-tenant scale needs it. CAS local/S3. …
```

```diff
-  API --> T[Temporal workflow]
+  API --> T[Durable campaign engine]
```

```diff
-| 0 Product, architecture and spikes | none | … graph+SMT/Temporal/launcher/cancel spike, threat ADR | …
+| 0 Product, architecture and spikes | none | … graph+SMT/durable-campaign/launcher/cancel spike, threat ADR | …
-| 13 Workflow + evidence | 6/11/12 | Temporal campaign, deterministic gates, shrinker, CAS, replay bundle | …
+| 13 Workflow + evidence | 6/11/12 | Durable campaign, deterministic gates, shrinker, CAS, replay bundle | …
```

## Rationale

- The durability contract the Master actually requires (RL-NFR-09 recovery after worker loss,
  RL-NFR-10 no second accepted plan on retries) is met and tested directly: `TestLeaseRecovery`,
  idempotency-key tests in `internal/campaign` and `internal/api`.
- The personal profile (one host, Compose) would otherwise need a Temporal server and its own
  persistence; that conflicts with constitution principle 7 (no infrastructure for a technology
  list) and RL-NFR-20 (reproducible install).
- Campaign steps are coarse (model, provision, rehearse, recover, package); there is no fan-out of
  thousands of activities that would justify a workflow engine today.

## Alternatives

1. Keep Temporal as written: one more stateful service in both profiles, a second persistence
   layer to back up (RL-NFR-11) and a second upgrade path.
2. Temporal only in the team profile: two durability implementations to test and keep consistent.

## Consequences

- One fewer service to operate and secure; recovery semantics stay in code the project tests.
- Fan-out across many workers is coarser than with a workflow engine; RL-NFR-08 (20 concurrent
  campaigns, fair queue) still has to be measured on a cluster and may reopen the decision.
- If rejected: Temporal integration becomes mandatory scope (worker, workflow definitions, Helm
  dependency, migration of the campaign store) and RL-NFR-09/10 evidence must be re-run.

## Tests

Existing: `internal/campaign/campaign_test.go::TestLeaseRecovery`, the concurrent-cap and stale-lease
tests in `internal/campaign/stale_test.go`. No behaviour changes with this RFC.
