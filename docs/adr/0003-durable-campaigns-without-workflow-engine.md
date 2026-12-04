# 0003 Durable campaigns on the metadata store, no workflow engine

Status: accepted (RL-NFR-09, RL-NFR-10)

**Context.** Campaigns run for minutes to hours, must survive worker loss and must not produce a
second accepted plan on retries.

**Decision.** A persisted state machine (`internal/campaign`) with leases, idempotent logical
steps, an event log (SSE) and idempotency keys, stored in PostgreSQL (team) or a JSON-backed
memory store (personal). Lost leases re-queue the campaign from its last persisted step.

**Consequences.** One fewer service to operate; recovery semantics are tested directly
(`TestLeaseRecovery`). Fan-out across many workers is coarser than a dedicated workflow engine.

**Alternatives.** Temporal (operationally heavy for the personal profile; can be revisited by ADR
when multi-tenant scale is measured).
