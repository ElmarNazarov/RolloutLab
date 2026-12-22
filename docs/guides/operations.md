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
* **User tokens** (global, e.g. the bootstrap admin token): `rolloutlab token list --user` and
  `rolloutlab token revoke --user <principal-id>` (REST: `GET /v1/tokens`,
  `DELETE /v1/tokens/{principal}`). A user sees and revokes its own tokens; the installation
  admin (the bootstrap principal, or the local OS user on the data dir) sees and revokes any user
  token. Revocation is audited as `user-token.revoke` and applies on the next request, open event
  streams and downloads included. A revoked or expired bootstrap token is replaced with a fresh
  one (stored 0600 in `<data-dir>/bootstrap-token`) when the server starts again. To lock a user
  out of a project without revoking its token, remove its membership (the owner membership is
  protected: promote another owner first).
* Rotate webhook secrets (`ROLLOUTLAB_WEBHOOK_SECRET_*`) and restart the API after a leak.

## Evidence retention and deletion

Finished campaigns keep their evidence (result, lab traces, bundles, evidence records, event data)
until `retainUntil`, set from the policy's `retention.evidenceDays` (default 30 days). Every
`serve`/`worker`/`mcp` process runs a retention sweep at start and then hourly.

```bash
rolloutlab artifacts hold    <campaign> --reason "legal request 42"   # blocks deletion and the sweep
rolloutlab artifacts release <campaign> --reason "request closed"
rolloutlab artifacts delete  <campaign> --reason "customer erasure"   # project owners only
```

Deletion needs project administration and a reason, is audited, and is refused while the campaign
runs or is under legal hold. It revokes the campaign's bundles, removes the CAS blobs and evidence
records, and replaces event data with `{"redacted":true}` (sequence numbers stay). State, verdict,
summary, history, plan and audit trail stay. Blobs that could not be removed are listed as pending
and retried by the next deletion call or sweep. Backups keep deleted data until they expire.

## Health checks

`rolloutlab doctor` reports the data dir, the planner, the lab runtime and the `metadata-store`
check (`postgres` or `file (state.json)`, informational). `--require-lab` exits `5` when no lab
runtime is reachable. `just compose-smoke` (CI job `compose-smoke`) starts the Compose stack under
the **separate** Compose project `rolloutlab-smoke`, waits for `/healthz`, asserts
`doctor --require-lab` reports `metadata-store: postgres`, and always tears down with
`docker compose down -v`; it never touches the volumes of a `rolloutlab` install. It needs ports
8480 and 3000 free.

## Notifications (outbox)

A terminal campaign state, its `finished` event and its outbox row are written in one atomic
commit (one PostgreSQL transaction, or one snapshot write in personal mode), so a crash never
leaves one without the others (RL-NFR-09). Every `serve --worker` process runs the outbox
dispatcher: it claims due rows by compare-and-swap, delivers them at least once, keeps
per-consumer acknowledgements (a retry never re-notifies a consumer that acknowledged), backs off
exponentially (1 s doubling, at most 10 min) and marks a row `dead` after 8 failed attempts, with an
`outbox.dead` audit event.

The built-in consumer notifies integrations: when a campaign started by a webhook ends, RolloutLab
POSTs JSON to the integration's optional `notifyUrl` (https only, no credentials in the URL) with
`X-RolloutLab-Delivery` (the outbox id, identical on every retry: drop repeats by it) and
`X-RolloutLab-Signature: sha256=<hex HMAC-SHA256 of the body with the integration's webhook
secret>`. Redirects are not followed; any non-2xx answer is retried. The body names the campaign,
state, verdict and gate and links the authenticated results API; it carries no evidence.

## Lab capacity

`maxParallelLabs` (default 2, hard cap 4) bounds the labs open at once across **all** campaigns of
a project (RL-NFR-01): every lab start reserves a project lab slot by compare-and-swap and waits for
a free one; a slot expires with the lab's lease if a worker dies. `maxConcurrentCampaigns` bounds
running campaigns, see Backpressure.

## Known behaviour and limitations

* Personal mode (memory store) is single-process per data dir; see the deployment guide.
* Webhook redeliveries can leave unreferenced immutable release records behind (they are never
  started twice; the campaign idempotency key de-duplicates).
* Every lab container, infrastructure (database, broker, cache) included, runs with a read-only
  root filesystem. Writable paths are size-capped tmpfs mounts: `/tmp`, `/var/tmp`, `/run`,
  `/var/cache`, the image `VOLUME` paths, the role's runtime dirs (for example
  `/var/run/postgresql`) and the paths the topology declares writable (compose `tmpfs:` and
  named-volume targets, Kubernetes `emptyDir` mounts, or the `rolloutlab.io/writable-paths` label,
  at most 7 clean absolute paths outside `/proc`, `/sys` and `/dev`). A database superuser's
  `COPY TO` or `lo_export` therefore reaches at most a bounded, throwaway tmpfs. Images that write
  anywhere else fail with `INFRA_ERROR`: declare the path. When an image ships files under a
  `VOLUME` path, the empty tmpfs hides them; the lab reports this as an UNKNOWN coverage gap
  instead of hiding it. Infra containers assume uid 999 (official postgres, rabbitmq and redis
  images).
* The lab credential scrubber drops env values that carry a credential by key name, inside the
  value (URL userinfo, `key=value` options including `-Dpassword=...`, JSON documents with a
  credential key at any depth, key material and well-known token shapes) or by shape (opaque
  base64-like tokens of 32+ characters mixing cases and digits). It is a heuristic: do not put
  real credentials into lab inputs.

## Backpressure

Budgets are clamped by server hard caps (wall time, candidates, transitions, parallel labs). A
campaign that hits a budget ends `INCONCLUSIVE` or `BUDGET_EXHAUSTED` with the reason; nothing is
silently truncated.

## Backup and restore (procedure)

Targets for the persistent profile: RPO ≤ 15 min, RTO ≤ 2 h. `scripts/drills/restore-drill.sh`
runs a timed drill (seed, `pg_dump -Fc` plus data-dir snapshot, destroy, restore, verify that the
campaign, its result and a still-trusted bundle survived); the last run is recorded in
`docs/benchmarks/restore-drill.md`. Snapshot the data dir with permissions preserved
(`tar -p`): a restored `signing.key` that is readable by group or other is refused at startup.

1. PostgreSQL metadata: continuous WAL archiving (team Compose profile, see
   [point-in-time recovery](../operations/pitr.md); drill: `docs/benchmarks/pitr-drill.md`) or
   `pg_dump -Fc` every 15 minutes.
2. `$ROLLOUTLAB_HOME`: snapshot `cas/` (content-addressed, append-only; with the S3 CAS back up
   or version the bucket instead), `signing.key` (the
   ed25519 bundle signing key; without it a new key is generated and previously issued bundles are
   no longer trusted), `bootstrap-token` and `plugins/` together with the database dump. The
   personal profile (no PostgreSQL) also needs `state.json`. Treat the snapshot as secret.
3. Restore: stop API and workers, restore PostgreSQL, restore the data directory, start the API,
   then workers. Campaigns that were running are re-queued by lease expiry; their earlier partial
   lab results are not trusted and are re-run.
4. Verify: `rolloutlab inspect` a recent bundle (it must report `trusted: true`; `false` means the
   signing key was not restored) and `rolloutlab replay` it.

## Upgrades

Database migrations run at start (goose) and are pinned by SHA-256; start-up refuses modified,
unknown or newer migrations. Procedure, `rolloutlab db status` and rollback (backup restore or
`rolloutlab db downgrade`): [Upgrades and rollback](../operations/upgrade.md). Roll the API first, then workers. Bundle manifests are
validated against their versioned schema and record the planner engine version; a bundle that does
not validate is refused, never partially trusted.
