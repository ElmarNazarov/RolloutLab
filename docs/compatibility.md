# Compatibility matrix (0.1.0)

Only the combinations below were exercised. Anything else is unsupported until tested; RolloutLab
reports unsupported inputs as `UNSUPPORTED` rather than guessing.

## Host and toolchains

| Component | Tested version | Notes |
|---|---|---|
| Docker Engine (lab runtime) | 29.7.2 (Docker Desktop, WSL2 backend) | Engine API over the local socket; labs on internal bridge networks |
| Go | 1.27.5 (`golang:1.27.5-bookworm`) | |
| Rust | 1.100.1 (`rust:1.100.1-bookworm`) | |
| Python | 3.13 (`python:3.13-slim`) | AI package and SDK require ≥ 3.12 |
| Node.js | 22 (`node:22-bookworm-slim`) | web UI, TypeScript SDK |
| Helm | 3.19.0 (lint/template only) | |
| S3-compatible object store (team CAS, WAL archive) | MinIO RELEASE.2026-12-21T00-09-29Z (`cgr.dev/chainguard/minio`, pinned by digest in `deploy/compose/compose.team.yaml`) through minio-go v7.4.1; other S3-compatible services are expected to work but are untested |
| Metadata PostgreSQL with WAL archiving | 17.6 (`deploy/docker/metadata-pitr.Dockerfile`); PITR drill `docs/benchmarks/pitr-drill.md` |
| Kubernetes (kind profile) | node image v1.34.0, kind v0.30.0 | kube lab runner (`worker.labMode: kube`); end-to-end in CI job `kind-e2e` (`scripts/dev/kind-e2e.sh`) |

## Lab targets

| Target | Status |
|---|---|
| PostgreSQL 17.6 (`postgres:17.6-bookworm`) | tested: migrations, backfill, snapshots (`pg_dump`/`pg_restore`), oracle queries |
| PostgreSQL 16.10 (`postgres:16.10-bookworm`) | implemented (same container and paths as 17; the image comes from the topology); Docker lab test `TestDockerPostgresMatrix` passed; CI job `lab-db-matrix` runs 16.10 and 17.6 |
| MySQL 8.4.6 (`mysql:8.4.6`) | implemented: hardened lab database, migrations and fixtures through the client, SELECT-only oracle account, acked-write checks, flags, `mysqldump` snapshots and restores; batched, resumable backfill (integer, decimal, date/time, character and binary keys; other key types `UNSUPPORTED`) Docker lab test `TestDockerMySQLBackfill` passed; atomic restores (verified scratch load, one `RENAME TABLE` swap; databases with views, routines, triggers or events `UNSUPPORTED`), checked against a MySQL 8.4.6 server, Docker lab test `TestDockerMySQLRestoreAtomic` passed; Docker lab test `TestDockerMySQLLab` passed |
| Other database versions | PostgreSQL other than 16/17, MySQL other than 8 and untagged images run, but are reported as an `UNKNOWN` lab note (no `TESTED_PASS`); MariaDB and other engines are `UNSUPPORTED` |
| HTTP services (JSON) | tested: version-directed workload, error classes, p95 latency |
| gRPC contracts (`proto`, `protoset`) | built-in import and wire-compatibility rules (breaking, lossy, mixed-window, compatible); breaking/lossy verdicts enter the model; unary workload calls over h2c; gRPC-only services are ready via grpc.health.v1 (`rolloutlab.io/protocol: grpc`); tested in the lab with the example grpc-go service (old/new callers against old/new replicas: read mismatches on renumbered fields, UNIMPLEMENTED for added RPCs, compatible change clean); streaming RPCs are classified, not exercised |
| Compose topology files (subset: image, environment, healthcheck, depends_on, deploy.replicas) | tested; hostile fields rejected |
| Kubernetes Deployments (strategy, replicas) | inventory only |
| Lab runtime profiles | `compose-pg`, `compose-pg-rabbitmq`, `compose-pg-kafka` and `compose-mysql` run full campaigns (a topology database of another engine than the profile names is an `UNKNOWN` lab note); any other runtime is `UNSUPPORTED` (`capabilities` lists the engine's runtimes) |
| Helm workers | `worker.labMode: model-only` (default) or `kube` (in-cluster lab: namespace per lab, restricted Pod Security, default-deny network policies; delay faults through a delay proxy pod; Kafka and Memcached infrastructure as in the Docker lab; stall faults switch the delay proxy pod to stall mode; Kafka, Memcached, delay and stall are exercised on kind in CI job `kind-e2e`) |
| RabbitMQ channels | run in the lab (`compose-pg-rabbitmq`): publishing, duplicates, out-of-order delivery where allowed, queue depth, drain; default exchange or contract-declared `direct`/`topic`/`fanout` exchanges with bindings (exchanges: Docker test `TestDockerRabbitExchanges` passed) |
| Kafka channels | `apache/kafka` 3.9.0 single-node KRaft broker in the lab (`compose-pg-kafka`): produce, topic creation, exact per-partition consumer-group lag, drain (Docker tests `TestDockerKafkaBrokerLag`, `TestDockerRehearsalKafkaAvroCorpus` passed); other Kafka-compatible images are `UNKNOWN` |
| Event encodings | JSON; Avro single-object encoding from contract record schemas (primitive, enum and nullable-union fields; other field types make the class `UNSUPPORTED`); no schema registry |
| Old-format event corpora | JSON lines from the release, replayed once to new consumers |
| Redis-protocol caches | run in the lab: old-shape seeds, flags and invalidation by contract key pattern (Docker tests `TestDockerBrokerCacheAndNetworkFaults`, `TestDockerRehearsalEventsCacheAndFaults` passed) |
| Memcached | `memcached` images run in the lab: seeds, flags, invalidation by key pattern (`lru_crawler metadump`; Docker test `TestDockerMemcachedCache` passed); other caches are `UNKNOWN` |
| Feature flags | toggles go to the flags table and to cache channels whose contract declares `flags` (contract key pattern); no external flag service |
| Faults (`compose-pg*`) | `crash` and `partialBackfill`; `delay`: TCP latency (`latencyMs`, optional `jitterMs`) per direction through a lab-owned delay proxy on the target's declared ports (ADR 0007; no UDP, packet loss or bandwidth limits); `stall`: target paused; `timeout`: target partitioned; `workerInterrupt`: one replica of an in-scope service or worker killed mid-window, restarted at once (single replica) or after the window (several), verified by an `ackedPresent` invariant (without one: `UNSUPPORTED`). The `delay` proxy needs the `rolloutlab-labproxy` binary next to `rolloutlab` or `ROLLOUTLAB_LABPROXY`; without it delays are `UNSUPPORTED` |

## Reference apps

| App | Status |
|---|---|
| FastAPI (`examples/warehouse`, Python 3.12.12) | inventory, planner and lab rehearsal tested |
| Go `net/http` + RabbitMQ worker (`examples/warehouse-go`, Go 1.27.5, pgx v5.13.0, amqp091-go v1.10.0) | inventory, lab manifest and planner tested; lab rehearsal passes (`TestDocker*ReferenceRehearsal`, `TestDockerNestJSWorkerRehearsal`) |
| NestJS (`examples/warehouse-nestjs`, NestJS 11.1.6, Node 22.21.1, pg 8.16.3) | inventory, lab manifest and planner tested; lab rehearsal passes (`TestDocker*ReferenceRehearsal`, `TestDockerNestJSWorkerRehearsal`) |
| Go Kafka worker (`examples/warehouse-go-kafka`, franz-go v1.22.4, kadm v1.20.1, consumer group, committed offsets) | inventory, lab manifest and planner tested; lab rehearsal passes (`TestDocker*ReferenceRehearsal`, `TestDockerNestJSWorkerRehearsal`) |
| NestJS RabbitMQ worker (`examples/warehouse-nestjs-worker`, NestJS 11.1.6, amqplib 2.4.4) | inventory, lab manifest and planner tested; lab rehearsal passes (`TestDocker*ReferenceRehearsal`, `TestDockerNestJSWorkerRehearsal`) |

## Migration recipe kinds

| Kind | Static analysis | Lab execution |
|---|---|---|
| `sql` (PostgreSQL DDL subset) | yes; unparsed statements are `UNKNOWN` | yes |
| `backfill` (declarative, batched, resumable) | yes | yes |
| `liquibase` via reference plugin `liquibase-formatted-sql@1.0.0` | yes | yes |
| `flyway` (versioned `V<version>__<desc>.sql`, repeatable `R__<desc>.sql`, undo `U<version>__<desc>.sql` as the recipe's `reversible`; runner `flyway/flyway:11.14.1` in tests) | yes, same parser as `sql`; other file names (and an undo script as forward step) `UNKNOWN` | implemented: pinned runner container, fixed argv, placeholders off; repeatable files run without a target version; Flyway OSS has no undo command, so the undo script runs as the reverse step and its version leaves the schema history (pending again); Docker lab test `TestDockerFlywayRunner` passed |
| `alembic` (one revision script; reference runner `deploy/runners/alembic`) | literal `op.*` calls of `upgrade()`/`downgrade()` and literal revision graphs (merge revisions, branch labels, `depends_on`); anything else `UNKNOWN` | implemented: pinned runner container, generated `alembic.ini` and `env.py`, stamp at every start revision (down revisions and `depends_on`), upgrade and downgrade; Docker lab tests `TestDockerAlembicRunner` and `TestDockerAlembicMergeRevision` passed |
| other | `UNKNOWN` unless a plugin adapter is activated | `UNSUPPORTED` |

Migration runners (`alembic`, `flyway`) run one container per step: the recipe's `runner` image (declared in `images`, digest-pinned), user 65534, read-only root filesystem, no capabilities, and a private internal network whose only other member is the lab database. In the kube lab each step runs in a runner pod of its own under restricted Pod Security (same user and filesystem rules, no service account token), outside the lab network, with NetworkPolicies that allow only the runner-to-database connection on the database port (kind test `TestKindMigrationRunner` passes in CI job `kind-e2e`).

## Public contracts

| Contract | Version |
|---|---|
| Release spec, project, contract, policy, lab manifest | `rolloutlab.io/v1` (`schemas/release/`) |
| Transition IR | `rolloutlab.io/ir/v1` |
| Plan result / plan | `rolloutlab.io/plan-result/v1`, `plan/v1` |
| Campaign result | `result/v1` |
| Bundle manifest | `bundle/v1` |
| Plugin manifest | `rolloutlab.io/plugin/v1`, contract `migration-adapter/v1` |
| REST | `/v1` (`internal/api/openapi.yaml`) |
| MCP | protocol via `modelcontextprotocol/go-sdk` v1.9.1 |

## Platform notes

| Platform | Behaviour |
|---|---|
| Linux/macOS (unix) | personal-mode data dir lock via `flock`; `signing.key` must be mode `0600` |
| Windows | data dir lock via `LockFileEx`; the `signing.key` DACL must allow only the owner, SYSTEM and Administrators (new keys get exactly that); the `windows` CI job runs it on `windows-latest` (`internal/bundle/keyacl_windows_test.go`); a first green run is still to be confirmed |
| Source files | files under `sourcePaths` are analysed up to 64 MiB each (configurable, at most 1 GiB), 256 MiB per tree and 128 MiB per release; larger files are digested and reported as `UNKNOWN` |
| Other platforms | the data dir lock is a no-op: never run two processes on one data dir |
| Filesystems without hard links | signing key creation falls back to an exclusive create |
| Docker Desktop bind mounts | files show `0777`; do not bind-mount `ROLLOUTLAB_HOME` (use a named volume) |

## Key libraries

chi v5.5.0, pgx v5.13.0, goose v3.30.2, jsonschema v6.0.3, cobra v1.10.2, go-oidc v3.22.0,
MCP Go SDK v1.9.1, protocompile v0.14.1, protobuf-go v1.36.12, petgraph 0.8, serde 1, Next.js 15.5.4, React 19.1.1, TypeScript 5.9.3, pydantic 2.
