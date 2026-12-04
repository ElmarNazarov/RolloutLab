# Operations

## Workers and leases

Campaign steps are persisted; a worker holds a lease per campaign and renews it. If a worker dies,
its lease expires and `rolloutlab worker` (or the in-process worker) re-queues the campaign from
the last persisted step. Logical steps are idempotent; duplicate deliveries do not create a second
accepted plan (RL-NFR-09, RL-NFR-10).

## Orphan cleanup

Every lab container and network carries `io.rolloutlab.lab`, `io.rolloutlab.project` and
`io.rolloutlab.lease-expires` labels. The reaper (run periodically by the worker) removes labs
whose campaign is no longer active or whose lease expired.

## Backpressure

Budgets are clamped by server hard caps (wall time, candidates, transitions, parallel labs). A
campaign that hits a budget ends `INCONCLUSIVE` or `BUDGET_EXHAUSTED` with the reason; nothing is
silently truncated.

## Backup and restore (procedure)

Targets for the persistent profile: RPO ≤ 15 min, RTO ≤ 2 h. These are targets; no timed drill has
been recorded yet.

1. PostgreSQL metadata: continuous WAL archiving or `pg_dump -Fc` every 15 minutes.
2. `$ROLLOUTLAB_HOME`: snapshot `cas/` (content-addressed, append-only), `keys/` (signing key) and
   `plugins/` together with the database dump.
3. Restore: stop API and workers, restore PostgreSQL, restore the data directory, start the API,
   then workers. Campaigns that were running are re-queued by lease expiry; their earlier partial
   lab results are not trusted and are re-run.
4. Verify: `rolloutlab inspect` a recent bundle (signature and CAS digests) and `rolloutlab replay` it.

## Upgrades

Database migrations run at start (goose). Roll the API first, then workers. Bundle manifests are
validated against their versioned schema and record the planner engine version; a bundle that does
not validate is refused, never partially trusted.
