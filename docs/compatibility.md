# Compatibility matrix (0.1.0-dev)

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
| Kubernetes (kind profile) | node image v1.34.0 | manifest-level, not executed in CI here |

## Lab targets

| Target | Status |
|---|---|
| PostgreSQL 17.6 (`postgres:17.6-bookworm`) | tested: migrations, backfill, snapshots (`pg_dump`/`pg_restore`), oracle queries |
| HTTP services (JSON) | tested: version-directed workload, error classes, p95 latency |
| Compose topology files (subset: image, environment, healthcheck, depends_on, deploy.replicas) | tested; hostile fields rejected |
| Kubernetes Deployments (strategy, replicas) | inventory only |
| Lab runtime profiles | `compose-pg` and `compose-pg-rabbitmq` run full campaigns; any other runtime is `UNSUPPORTED` (`capabilities` lists the engine's runtimes) |
| Helm workers | `worker.labMode: model-only` only (no in-cluster lab; `dedicated-runner` was removed) |
| RabbitMQ channels | run in the lab (`compose-pg-rabbitmq`): publishing, duplicates, queue depth, drain; queues on the default exchange only |
| Kafka channels | model only (`UNSUPPORTED` in the lab) |
| Redis-protocol caches | run in the lab: invalidation steps; other caches are `UNKNOWN` |
| Feature flags | toggles are mirrored to the lab cache and flags table; no external flag service |
| Faults (`compose-pg*`) | `crash` and `partialBackfill`; `delay`: TCP latency (`latencyMs`, optional `jitterMs`) per direction through a lab-owned delay proxy on the target's declared ports (ADR 0007; no UDP, packet loss or bandwidth limits); `stall`: target paused; `timeout`: target partitioned; `workerInterrupt`: one replica of an in-scope service or worker killed mid-window, restarted at once (single replica) or after the window (several), verified by an `ackedPresent` invariant (without one: `UNSUPPORTED`). The `delay` proxy needs the `rolloutlab-labproxy` binary next to `rolloutlab` or `ROLLOUTLAB_LABPROXY`; without it delays are `UNSUPPORTED` |

## Reference apps

| App | Status |
|---|---|
| FastAPI (`examples/warehouse`, Python 3.12.12) | inventory, planner and lab rehearsal tested |
| Go `net/http` + RabbitMQ worker (`examples/warehouse-go`, Go 1.27.5, pgx v5.13.0, amqp091-go v1.10.0) | inventory, lab manifest and planner tested; lab rehearsal written, not yet run |
| NestJS (`examples/warehouse-nestjs`, NestJS 11.1.6, Node 22.21.1, pg 8.16.3) | inventory, lab manifest and planner tested; lab rehearsal written, not yet run |
| Kafka workers | inventory recognises producers/consumers; no lab (`UNSUPPORTED`) |

## Migration recipe kinds

| Kind | Static analysis | Lab execution |
|---|---|---|
| `sql` (PostgreSQL DDL subset) | yes; unparsed statements are `UNKNOWN` | yes |
| `backfill` (declarative, batched, resumable) | yes | yes |
| `liquibase` via reference plugin `liquibase-formatted-sql@1.0.0` | yes | yes |
| `alembic`, `flyway`, other | `UNKNOWN` unless a plugin adapter is activated | `UNSUPPORTED` |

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
MCP Go SDK v1.9.1, petgraph 0.8, serde 1, Next.js 15.5.4, React 19.1.1, TypeScript 5.9.3, pydantic 2.
