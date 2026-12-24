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
* Rotate webhook secrets (`ROLLOUTLAB_WEBHOOK_SECRET_*`) after a leak: with `_FILE` mounts the new
  secret applies on the next delivery; during a planned rotation the previous secret stays valid
  until `_PREVIOUS_UNTIL`. Service tokens: `rolloutlab token rotate --project p <id> [--grace 1h]`;
  bundle signing key: `rolloutlab keys rotate`. Procedures: [secrets.md](secrets.md).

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

Admission is bounded per project (RL-NFR-08): when a project already has
`ROLLOUTLAB_MAX_QUEUED_PER_PROJECT` campaigns waiting for a worker (default 20, at most 500; Helm
`maxQueuedPerProject`), a new submission is refused with HTTP 429, problem code `RESOURCE_LIMIT`, the
fields `queued`, `queueLimit`, `running` and `retryAfterSeconds`, and a `Retry-After` header. Nothing
is stored for a refused submission; an idempotent repeat of an admitted one is still answered.
Campaigns waiting for an approval or an input are not backlog. Within one API process the check is
serialised per project; with several API replicas the limit can be passed by at most the number of
concurrent submissions.

Beyond the per-project limit the server sheds load (RL-NFR-08, specification 17.4):

* **Global backlog.** When the campaigns waiting for a worker across all projects reach
  `ROLLOUTLAB_MAX_QUEUED_GLOBAL` (default 200, at most 10000; Helm `loadShedding.maxQueuedGlobal`), a
  submission to any project is refused with HTTP **503**, problem code `RESOURCE_LIMIT`, the fields
  `scope=server`, `queuedGlobal`, `globalQueueLimit` and `retryAfterSeconds`, and `Retry-After`.
  Nothing is stored. The check is serialised per project only, so concurrent submissions to different
  projects (or through several API replicas) can pass the limit together.
* **Concurrent requests.** Each API process serves at most `ROLLOUTLAB_MAX_INFLIGHT_REQUESTS`
  requests at once (default 256, at most 65536; Helm `loadShedding.maxInFlightRequests`) over the
  REST API, `/mcp` and the webhook receiver. A request beyond that is answered at once, before
  authentication, with HTTP **503**, `RESOURCE_LIMIT`, the fields `reason=server_busy`, `maxInFlight`
  and `retryAfterSeconds` (5) and `Retry-After`; nothing waits in an unbounded queue. `/healthz` and
  campaign event streams (SSE, `Accept: text/event-stream`, bounded by their own maximum duration)
  are never shed; the same events path read as JSON (`?format=json` or no SSE `Accept`) counts like
  any other request.
* **Slow request bodies.** An admitted request has `ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS`
  (default 120, at most 3600; Helm `loadShedding.requestBodyTimeoutSeconds`) to send its body; a
  slower body read fails, the request ends and its slot is freed, so clients that send headers and
  then trickle the body cannot hold every slot. The deadline covers only the body: requests without
  one and SSE streams are unaffected, and handlers keep working after the body is read. Raise it for
  large bundle imports (up to 256 MiB) over slow links.

Both count in `rolloutlab_requests_shed_total{reason}` (`in_flight_limit`, `global_queue_full`); the
alert `RolloutLabRequestsShed` fires after 10 minutes of continuous shedding. Clients retry after
`Retry-After`; a 503 is never a verdict.

## Graceful shutdown

`rolloutlab serve`, `rolloutlab worker` and `rolloutlab mcp` stop on SIGTERM as on Ctrl-C (Kubernetes,
Docker and systemd stop processes with SIGTERM). The API stops accepting connections and drains
in-flight requests for up to 20 s. A worker cancels its running campaign, releases the lease (the
campaign is re-queued at once and the release does not count toward the poison cap) and tears down
its lab; a worker killed before that is recovered by lease expiry and the orphan-lab reaper. The Helm
chart gives the API and web pods a 5 s preStop pause (endpoints drop the pod before SIGTERM) and the
workers a 90 s grace period (`gracefulShutdown.*`); the Compose file waits 100 s before SIGKILL.

Workers claim fairly across projects: the project with the fewest running campaigns first, then the
least recently served project (round robin, also with a single worker), then the longest-waiting
queue; inside a project the queue is FIFO. The k6 script `benchmarks/load/fairness.js` measures
this (`scripts/bench/fairness.sh` on Compose, the last step of `scripts/dev/kind-e2e.sh` on kind).

## Metrics and alerts

`rolloutlab serve` and `rolloutlab worker` serve Prometheus metrics at `/metrics` with
`--metrics-listen <addr>` (off by default; like the API it binds only addresses outside lab
networks). Bind it to loopback or a private monitoring network: it carries project ids and counters,
never payloads, prompts or secrets. Project labels are bounded (100 per process, then `_other`).

| Metric | Meaning |
|---|---|
| `rolloutlab_queue_depth{project}`, `rolloutlab_campaigns_running{project}`, `rolloutlab_queue_oldest_wait_seconds{project}` | read from the metadata store at scrape time |
| `rolloutlab_queue_wait_seconds{project}` | histogram of QUEUED → leased, observed by the claiming worker |
| `rolloutlab_admission_queue_limit`, `rolloutlab_admission_rejected_total{project,reason}` | backlog limit and refused submissions (`queue_full`: 429; `global_queue_full`: 503) |
| `rolloutlab_requests_shed_total{reason}` | requests shed with 503 and `Retry-After` (`in_flight_limit`, `global_queue_full`) |
| `rolloutlab_campaigns_finished_total{project,state}` | terminal states, `BUDGET_EXHAUSTED` included |
| `rolloutlab_budget_exhausted_total{project,resource}`, `rolloutlab_campaign_budget_used_ratio{resource}` | wall-clock and lab-slot exhaustion; share of the wall budget used |
| `rolloutlab_lease_acquired_total{reason}`, `rolloutlab_lease_expired_total`, `rolloutlab_lease_steals_total`, `rolloutlab_lease_lost_total`, `rolloutlab_campaigns_poisoned_total` | worker leases (RL-NFR-10) |
| `rolloutlab_artifact_integrity_failures_total{op}` | CAS reads whose bytes no longer match the digest |
| `rolloutlab_model_calls_total{provider,outcome}`, `rolloutlab_model_tokens_used`, `rolloutlab_model_token_budget`, `rolloutlab_model_budget_exhausted` | written by `rolloutlab-ai suggest --metrics-file` (textfile, e.g. node_exporter textfile collector); the control plane makes no model calls |

`deploy/observability` holds a pinned Prometheus and Grafana Compose profile
(`docker compose -f deploy/observability/compose.yaml --profile observability up -d --build`), the
scrape configuration, a provisioned read-only dashboard and the alert rules
(`prometheus/rules/rolloutlab-alerts.yml`: backlog, refusals, starvation, no queue progress, budget
exhaustion, model budget and errors, lease expiry and steal storms, poison campaigns, artifact
corruption, scrape target down) with promtool unit tests (`prometheus/tests`, run in CI). The Helm
chart renders them as a `PrometheusRule` and scrapes with a `ServiceMonitor` when
`metrics.enabled`, `metrics.serviceMonitor.enabled` and `metrics.prometheusRule.enabled` are set
(prometheus-operator CRDs required; `metrics.scraperNamespaceSelector` opens the metrics port to the
monitoring namespace). Thresholds are starting points, not measured service levels.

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
