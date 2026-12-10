# Operations

## Workers and leases

Campaign state is persisted; a worker holds a lease per campaign and renews it. If a worker dies,
its lease expires and `rolloutlab worker` (or the in-process worker) re-queues the campaign, which
then **restarts from the beginning** (a new attempt; partial lab results of the lost attempt are
not reused). Duplicate deliveries do not create a second accepted plan (RL-NFR-09, RL-NFR-10).

## Orphan cleanup

Every lab container and network carries `io.rolloutlab.lab`, `io.rolloutlab.project` and
`io.rolloutlab.lease-expires` labels. The reaper runs periodically in **every worker process**:
`serve --worker`, `worker`, `mcp`, and the local CLI while it drives a campaign in-process
(`plan`/`rehearse --wait` without `--server`). It lists the lab objects first and only then
snapshots the campaign store, so a lab created after its campaign was claimed is always judged
against that claim (RL-NFR-10, RL-FR-34):

* labs of finished, cancelled or abandoned campaigns (terminal, re-queued, dead worker, unknown
  campaign) are reaped at once;
* labs of a campaign under a live lease are never reaped;
* a non-terminal campaign whose lease lapsed less than `LeaseGrace` (5 minutes) ago is protected:
  within that grace only the lab's own `io.rolloutlab.lease-expires` label can make it collectable.

A retried campaign reuses its deterministic lab ids; leftovers of a killed worker are replaced
when the lab starts again. When a local CLI campaign is interrupted (Ctrl-C or `--timeout`), the
CLI cancels the campaign and runs one bounded reap pass (2 minutes) for that campaign's labs; it
prints whether the lab resources were removed or why the reap failed.

## Access revocation (runbook)

* **Service tokens** (CI, operator): `rolloutlab token list --project p` shows the project's
  service principals (id, name, scopes, revoked, expiry; never the secret).
  `rolloutlab token revoke --project p <principal-id>` revokes one; it is idempotent. Both work
  locally or against a server with `--server`/`--token`; the REST equivalents are
  `GET /v1/projects/{p}/tokens` and `DELETE /v1/projects/{p}/tokens/{principal}` (also in the
  Python and TypeScript SDKs). Revocation takes effect on the next request, downloads included.
* **User tokens** (global, e.g. the bootstrap token) have no revocation surface. Disable a user
  by removing all of its project memberships (the owner membership is protected: promote another
  owner first).
* Rotate webhook secrets (`ROLLOUTLAB_WEBHOOK_SECRET_*`) and restart the API after a leak.

## Health checks

`rolloutlab doctor` reports the data dir, the planner, the lab runtime and the `metadata-store`
check (`postgres` or `file (state.json)`, informational). `--require-lab` exits `5` when no lab
runtime is reachable. `just compose-smoke` (CI job `compose-smoke`) starts the Compose stack under
the **separate** Compose project `rolloutlab-smoke`, waits for `/healthz`, asserts
`doctor --require-lab` reports `metadata-store: postgres`, and always tears down with
`docker compose down -v`; it never touches the volumes of a `rolloutlab` install. It needs ports
8480 and 3000 free.

## Known behaviour and limitations

* Personal mode (memory store) is single-process per data dir; see the deployment guide.
* State, event and outbox writes are not one atomic transaction, and the outbox is write-only (no
  dispatcher, retry or de-duplication); consumers must poll campaign state (RL-NFR-09).
* `maxParallelLabs` is enforced within one campaign, not across the campaigns of a project
  (RL-NFR-01); `maxConcurrentCampaigns` bounds the latter, see Backpressure.
* Webhook redeliveries can leave unreferenced immutable release records behind (they are never
  started twice; the campaign idempotency key de-duplicates).
* Lab infrastructure containers (database, broker, cache) keep a writable root filesystem without
  a size cap; application containers get a read-only rootfs with tmpfs on `/tmp`, `/var/tmp`,
  `/run`, `/var/cache` and their image `VOLUME` paths. Images that write elsewhere fail with
  `INFRA_ERROR`; a tmpfs over an image `VOLUME` hides content shipped there. Infra containers
  assume uid 999 (official postgres, rabbitmq and redis images). Kubernetes lab pods get only a
  `/tmp` emptyDir.
* The lab credential scrubber is pattern-based: option strings (`JAVA_OPTS -Dpassword=...`), JSON
  values under harmless keys and opaque tokens are caught only by key name. Do not put real
  credentials into lab inputs.

## Backpressure

Budgets are clamped by server hard caps (wall time, candidates, transitions, parallel labs). A
campaign that hits a budget ends `INCONCLUSIVE` or `BUDGET_EXHAUSTED` with the reason; nothing is
silently truncated.

## Backup and restore (procedure)

Targets for the persistent profile: RPO ≤ 15 min, RTO ≤ 2 h. These are targets; no timed drill has
been recorded yet.

1. PostgreSQL metadata: continuous WAL archiving or `pg_dump -Fc` every 15 minutes.
2. `$ROLLOUTLAB_HOME`: snapshot `cas/` (content-addressed, append-only), `signing.key` (the
   ed25519 bundle signing key; without it a new key is generated and previously issued bundles are
   no longer trusted), `bootstrap-token` and `plugins/` together with the database dump. The
   personal profile (no PostgreSQL) also needs `state.json`. Treat the snapshot as secret.
3. Restore: stop API and workers, restore PostgreSQL, restore the data directory, start the API,
   then workers. Campaigns that were running are re-queued by lease expiry; their earlier partial
   lab results are not trusted and are re-run.
4. Verify: `rolloutlab inspect` a recent bundle (it must report `trusted: true`; `false` means the
   signing key was not restored) and `rolloutlab replay` it.

## Upgrades

Database migrations run at start (goose). Roll the API first, then workers. Bundle manifests are
validated against their versioned schema and record the planner engine version; a bundle that does
not validate is refused, never partially trusted.
