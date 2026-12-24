<div align="center">

<img src="docs/assets/banner.svg" alt="RolloutLab: rehearse a release rollout before it reaches anyone" width="100%">

<br>

[![CI](https://github.com/ElmarNazarov/RolloutLab/actions/workflows/ci.yml/badge.svg)](https://github.com/ElmarNazarov/RolloutLab/actions/workflows/ci.yml)
[![Stage](https://img.shields.io/badge/stage-0.1.1-f59e0b)](#project-status)
[![Requirements](https://img.shields.io/badge/requirements-74%20verified%2C%200%20accepted%20of%2098-2dd4bf)](docs/specifications/traceability.yaml)
[![License](https://img.shields.io/badge/license-Apache--2.0-3b82f6)](LICENSE)

![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![Rust](https://img.shields.io/badge/Rust-1.100-000000?logo=rust&logoColor=white)
![TypeScript](https://img.shields.io/badge/TypeScript-Next.js-3178C6?logo=typescript&logoColor=white)
![Python](https://img.shields.io/badge/Python-3.13-3776AB?logo=python&logoColor=white)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16%20%7C%2017-4169E1?logo=postgresql&logoColor=white)
![MySQL](https://img.shields.io/badge/MySQL-8-4479A1?logo=mysql&logoColor=white)

[Quick start](#quick-start) · [How it works](#how-it-works) · [Status](#project-status) · [Roadmap](#roadmap) · [Docs](#documentation)

</div>

---

Old code, new code and a half-migrated database all run at the same time during a rollout. Each
piece can be correct while the **order** is what breaks production.

RolloutLab models a release (service versions, schema migrations, backfills, flags, event channels)
as a state machine and searches for orders in which every intermediate state keeps your invariants.
It then rehearses the best ones, **and the order your pull request proposes**, in a disposable,
network-isolated lab with real containers and a real database.

```console
$ rolloutlab rehearse --dir warehouse --spec release.yaml --approve
Verdict TESTED_PASS   negative control DETECTED:pr-author

CANDIDATE           MODEL         LAB              RECOVERY
cand-01-b4a1541b *  MODEL_PASS    TESTED_PASS      @2:ROLLBACK_TESTED @4:FORWARD_TESTED
pr-author           MODEL_UNSAFE  OBSERVED_UNSAFE  -

  pr-author: api@old writes rows lacking backfilled:orders.shipping_status after it was established
```

<sub>Output shortened: the origin and action columns and the coverage note are omitted.</sub>

> [!IMPORTANT]
> RolloutLab never deploys anything and never says "safe". A verdict covers only the versions,
> workload, data and lab runtime that were tested. Uncertainty is never reported as a pass.

## What you get

| | |
|---|---|
| **A tested order** | Candidate plans checked in a model, then run step by step against real containers |
| **A counterexample** | The shortest sequence that breaks an invariant when the proposed order is unsafe |
| **Recovery evidence** | Rollback, reverse migration, roll-forward and restore tried at chosen checkpoints |
| **A signed bundle** | A replayable Rollout Plan Bundle that others can verify and rehearse again |
| **A strict CI gate** | Exit code `0` only for a tested pass under your policy |

## How it works

```mermaid
flowchart LR
    R["Release spec<br/>services, migrations,<br/>invariants"] --> M["Transition model"]
    M --> P["Bounded planner<br/>(Rust)"]
    P -->|best candidates| L["Isolated lab<br/>(Docker)"]
    PR["Order proposed<br/>in the PR"] --> L
    L --> O["Invariant checks<br/>at every step"]
    O --> T["Recovery trials"]
    T --> V{"Verdict"}
    V -->|TESTED_PASS| B["Signed bundle<br/>+ CI gate"]
    V -->|OBSERVED_UNSAFE| C["Counterexample"]
    V -->|INCONCLUSIVE| G["Listed coverage gaps"]
```

| Verdict | Meaning |
|---|---|
| `TESTED_PASS` | Passed in the model and in repeated lab runs, for the tested profile only |
| `OBSERVED_UNSAFE` | An invariant was seen to break in the lab |
| `MODEL_ONLY` | Checked in the model, not in the lab |
| `INCONCLUSIVE` | The evidence is not sufficient; the gaps are listed |
| `NO_TESTED_PLAN` | No candidate plan earned a tested pass |

## Quick start

You need Docker and Git. This runs the signed `0.1.1` release image against the fictional warehouse
example: the planned order earns `TESTED_PASS` and the order the pull request proposes is
`OBSERVED_UNSAFE`.

<!-- ci:run expect="Verdict TESTED_PASS" expect="OBSERVED_UNSAFE" -->
```bash
VERSION=0.1.1
git clone --depth 1 --branch "v$VERSION" https://github.com/ElmarNazarov/RolloutLab.git && cd RolloutLab

docker pull "ghcr.io/elmarnazarov/rolloutlab:$VERSION"
docker build -t rolloutlab-example/warehouse-api:v1 examples/warehouse/app/v1
docker build -t rolloutlab-example/warehouse-api:v2 examples/warehouse/app/v2
docker pull postgres:17.6-bookworm

docker run --rm --user 0 -v /var/run/docker.sock:/var/run/docker.sock --entrypoint sh "ghcr.io/elmarnazarov/rolloutlab:$VERSION" -c '
  cd /tmp && rolloutlab init wh && rolloutlab release pin --dir wh &&
  rolloutlab rehearse --dir wh --spec release.yaml --approve'
```

> [!WARNING]
> Mounting the Docker socket is equivalent to root access. Do this only on your own machine and
> with repositories you trust.

To check the image signature before you run it, follow [Install from a release](docs/guides/install.md).
To build the image from source instead, run
`docker build -f deploy/docker/Dockerfile -t rolloutlab/rolloutlab:dev .` and use that tag.
The [quick start guide](docs/guides/quickstart.md) covers each step: inspect, plan, approve,
rehearse, export, replay and gate. CI runs this block, the install guide and the quick start guide
on a fresh runner against the published release ([install-from-docs](.github/workflows/install-from-docs.yml)).

## Project status

**Stage: `0.1.1`, early public release, active development.** The core flow works end to end on the reference project.
There is no stable (1.0) release yet, and contracts may still change.

Requirement statuses follow the lifecycle of the specification (§16.3): **verified** means every
listed test exists and runs green in CI with no known gap; **implemented** means the code exists but
gaps remain or some tests do not run in CI; **blocked** waits for an owner decision; **accepted**
needs a recorded owner or maintainer approval ([docs/approvals](docs/approvals/README.md)), and none
is recorded yet.

| Requirements | Verified | Implemented | Blocked | Accepted |
|---|---:|---:|---:|---:|
| Functional (`RL-FR`) | 32 | 4 | 0 | 0 |
| Non-functional (`RL-NFR`) | 11 | 9 | 0 | 0 |
| Acceptance tests (`RL-T`) | 28 | 2 | 0 | 0 |
| Process (`SD`) | 3 | 7 | 2 | 0 |
| **Total (98)** | **74** | **22** | **2** | **0** |

| Area | State |
|---|---|
| Planner, invariant checker, counterexample reducer | ✅ Working |
| Docker lab with PostgreSQL 16/17 and MySQL 8, faults and recovery trials | ✅ Working |
| Migrations: SQL, Liquibase, Flyway (repeatable, undo) and Alembic (merge revisions) in the lab and on kind; atomic MySQL restore | ✅ Working |
| Faults: crash, timeout, proxy latency, stall, worker interruption | ✅ Working |
| Kafka and RabbitMQ (topic/fanout) events, JSON and Avro, out-of-order delivery | ✅ Working |
| Redis and Memcached caches with contract key patterns and seeds | ✅ Working |
| API contracts: OpenAPI and gRPC | ✅ Working |
| Reference apps: FastAPI, Go net/http with a RabbitMQ worker, NestJS, Go Kafka worker, NestJS RabbitMQ worker | ✅ Working |
| Real open-source scenarios (umami, miniflux, supabase/auth) with a lab go/no-go and an analog comparison | ✅ Working |
| REST API, CLI, MCP server, webhooks, SDKs | ✅ Working |
| Team profile: S3-compatible CAS, point-in-time recovery of the metadata database, digest-pinned migrations | ✅ Working |
| Web UI in English and Russian | ✅ Working |
| Signed bundles and CI gate (Linux and Windows) | ✅ Working |
| Kubernetes lab (kind, Helm with TLS and operator, proxy faults, Kafka, Memcached, network-policy partitions, dedicated lab nodes, node-loss and restore drills) | 🟡 `TESTED_PASS` on kind in CI, including multi-node placement and node-loss and restore drills; no dedicated cluster run yet |
| Security review | 🟡 Internal scans and triage ([report](docs/security/internal-review-2026-12.md)); independent review not done |

Every requirement, its tests, its known gaps and its links to feature folders, tasks, pull requests
and releases are listed in [traceability.yaml](docs/specifications/traceability.yaml)
(`just spec-trace` prints the table).

## Roadmap

- [x] Transition model, bounded planner and counterexamples
- [x] Isolated Docker lab, workload, oracle and recovery trials
- [x] API, CLI, MCP, web UI, SDKs and plugins
- [x] RabbitMQ, Redis and network faults in the lab
- [x] Kafka in the lab, exchanges, Avro and out-of-order delivery
- [x] PostgreSQL 16/17, MySQL 8, Flyway and Alembic in the lab
- [x] gRPC contracts; Go and NestJS reference apps
- [x] Proxy latency and worker interruption faults
- [x] Lab runner inside a Kubernetes cluster (kind)
- [x] Real open-source rollout scenarios with a lab go/no-go
- [ ] Lab runs on a dedicated Kubernetes cluster
- [x] Performance measurements on the reference host ([results](docs/benchmarks/reference-host.md))
- [x] RolloutBench lab v1: 74 lab campaigns with a committed holdout ([results](benchmarks/lab/README.md))
- [ ] Independent security review
- [x] First signed public release with an SBOM ([v0.1.0](https://github.com/ElmarNazarov/RolloutLab/releases/tag/v0.1.0))

## Interfaces

| Interface | What it offers |
|---|---|
| **CLI** | `rolloutlab` with a [command reference](docs/reference/cli.md) and [documented exit codes](docs/reference/exit-codes.md) |
| **REST** | `/v1` with an [OpenAPI document](internal/api/openapi.yaml) ([reference](docs/reference/api.md)), idempotency keys and SSE events |
| **Web UI** | Evidence, recovery lab, bundles, settings and operations in [`apps/web`](apps/web) |
| **MCP** | Ten scoped tools plus a read-only evidence viewer (MCP App) over stdio or HTTP; [approval stays with people](docs/guides/mcp.md) |
| **CI** | GitHub and GitLab webhooks and a [strict gate](docs/guides/ci-integration.md) |
| **SDKs** | [Python](sdk/python) and [TypeScript](sdk/typescript) |
| **Plugins** | Data-only [migration, contract and runtime adapters](docs/guides/plugins.md) |

<details>
<summary><b>Repository layout</b></summary>

| Path | Contents |
|---|---|
| `crates/` | Transition model, planner, solver protocol and counterexample reducer (Rust) |
| `internal/`, `cmd/` | Control plane, lab, campaigns, bundles, API, CLI, MCP and operator (Go) |
| `apps/web` | Web UI (Next.js) |
| `ai/` | Optional suggestions; the provider is off by default (Python) |
| `sdk/` | Python and TypeScript clients |
| `schemas/` | JSON Schemas of the public contracts |
| `examples/` | Fictional warehouse project (FastAPI, Go, NestJS), gRPC example and reference plugins |
| `benchmarks/` | RolloutBench |
| `deploy/` | Docker, Compose, Helm and kind |

</details>

## Development

Toolchains: Go 1.27, Rust 1.100, Python 3.13, Node 22, Docker and [just](https://just.systems).

```bash
just build        # planner, Go binaries, web UI
just test         # unit, property and contract tests
just test-lab     # lab tests with real containers
just lint
just spec-check   # requirements, traceability and repository consistency
```

Without native toolchains, use the pinned containers in `scripts/dev/`.

## Documentation

| Use it | Understand it | Contribute |
|---|---|---|
| [Quick start](docs/guides/quickstart.md) | [Specification](docs/specifications/technical-specification.md) | [Contributing](CONTRIBUTING.md) |
| [Install from a release](docs/guides/install.md) | [Architecture decisions](docs/adr/README.md) | [Code of conduct](CODE_OF_CONDUCT.md) |
| [Deployment](docs/guides/deployment.md) | [Threat model](docs/security/threat-model.md) | [Security policy](SECURITY.md) |
| [Operations](docs/guides/operations.md) | [Benchmarks](benchmarks/README.md) | [Changelog](CHANGELOG.md) |
| [Upgrades and rollback](docs/operations/upgrade.md) | [Compatibility](docs/compatibility.md) | |
| [Point-in-time recovery](docs/operations/pitr.md) | [Support policy and EOL dates](docs/support-policy.md) | |
| [Reference: CLI, API, configuration, exit codes](docs/reference/README.md) | [Glossary](docs/reference/glossary.md) | |

## License

[Apache-2.0](LICENSE). The warehouse example and all fixture data are fictional.
