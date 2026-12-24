<div align="center">

<img src="docs/assets/banner.svg" alt="RolloutLab: rehearse a release rollout before it reaches anyone" width="100%">

<p><b>RolloutLab rehearses a software release in a sealed local lab before it reaches production,<br>
and tells your team whether the order of the steps is safe, with signed evidence to prove it.</b></p>

[![CI](https://github.com/ElmarNazarov/RolloutLab/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/ElmarNazarov/RolloutLab/actions/workflows/ci.yml)
[![Install from docs](https://github.com/ElmarNazarov/RolloutLab/actions/workflows/install-from-docs.yml/badge.svg?branch=main)](https://github.com/ElmarNazarov/RolloutLab/actions/workflows/install-from-docs.yml)
[![Supply chain](https://github.com/ElmarNazarov/RolloutLab/actions/workflows/supply-chain.yml/badge.svg?branch=main)](https://github.com/ElmarNazarov/RolloutLab/actions/workflows/supply-chain.yml)
[![Release](https://img.shields.io/github/v/release/ElmarNazarov/RolloutLab?label=release&color=f59e0b)](https://github.com/ElmarNazarov/RolloutLab/releases/latest)
[![Licence](https://img.shields.io/badge/licence-Apache--2.0-3b82f6)](LICENSE)

[The problem](#the-problem-in-plain-words) ·
[How it works](#how-it-works) ·
[Verdicts](#what-the-verdicts-mean) ·
[Quick start](#quick-start) ·
[FAQ](#faq) ·
[For engineers](#for-engineers) ·
[Status](#project-status) ·
[Docs](#documentation)

</div>

---

> [!IMPORTANT]
> **RolloutLab never deploys anything and never touches production.** It only works in a disposable lab
> on your own machine or cluster. It also never says "safe" in general: a verdict covers exactly the
> versions, data and lab that were tested, and any doubt is reported as doubt, never as a pass.

## The problem in plain words

Shipping a new version of an application is rarely one switch. A typical release has several steps:
change the database, start the new version of a service, fill in new data, switch a feature on, clean
up the old columns. For a while, **old and new pieces run side by side**.

Each step can be correct on its own and the release can still break, because the **order** was wrong.
The old version of a service may keep writing data that the new database no longer accepts, or a
clean-up step may remove something the old version still reads. These failures happen only in the
middle of a rollout, so ordinary tests (which check the "before" and "after") do not see them.

> **An everyday analogy.** Renovating a kitchen while the family still cooks in it. The new cabinets are
> fine and the new plumbing is fine, but if the old sink is removed before the new one is connected,
> nobody can wash dishes for a day. RolloutLab is the dress rehearsal of the renovation plan: it walks
> through every step with a stand-in kitchen and tells you which order keeps the kitchen working the
> whole time.

**Who it is for**

| You are | RolloutLab gives you |
|---|---|
| A developer | A tested order for your migrations and deployments, or the shortest sequence of steps that breaks |
| A reviewer or tech lead | A clear verdict on the order a pull request proposes, attached as a signed file |
| A release or platform engineer | A strict CI gate that passes only on tested evidence, plus tested rollback and restore points |
| A manager | An answer to "is this release order safe to try?" backed by a lab run, not an opinion |

## How it works

1. **Describe the release.** A short YAML file lists the old and new version of each service, the database
   migrations, data fills (backfills), feature flags and message channels, plus the rules that must never
   break (for example "every order has a shipping status").
2. **RolloutLab searches for safe orders.** It turns the release into a model of every in-between state and
   searches for orders in which the rules hold at every step. If the order proposed in the pull request is
   unsafe, it finds the shortest sequence that breaks it.
3. **It rehearses them for real.** The best orders, and the order from the pull request, run step by step in
   an isolated lab: real containers of the old and new versions, a real database, real brokers and caches,
   with real traffic and injected faults, on a network with no way out.
4. **It tries the way back.** At chosen points it tries rollback, reverse migration, roll forward and restore,
   and records what worked.
5. **It hands you a verdict and the evidence.** A signed, replayable bundle that anyone can verify and run
   again, and an exit code your CI can use as a gate.

```mermaid
flowchart LR
    R["Release description<br/>services, migrations,<br/>rules that must hold"] --> M["Model of every<br/>in-between state"]
    M --> P["Search for<br/>safe orders"]
    P -->|best candidates| L["Isolated lab<br/>real containers,<br/>real database"]
    PR["Order proposed<br/>in the pull request"] --> L
    L --> O["Rules checked<br/>after every step"]
    O --> T["Rollback and<br/>restore trials"]
    T --> V{"Verdict"}
    V -->|TESTED_PASS| B["Signed bundle<br/>+ CI gate"]
    V -->|OBSERVED_UNSAFE| C["The exact steps<br/>that break"]
    V -->|INCONCLUSIVE and others| G["Listed gaps,<br/>never a pass"]
```

This is what it looks like on the fictional warehouse example that ships with the project:

```console
$ rolloutlab rehearse --dir warehouse --spec release.yaml --approve
Verdict TESTED_PASS   negative control DETECTED:pr-author

CANDIDATE           MODEL         LAB              RECOVERY
cand-01-b4a1541b *  MODEL_PASS    TESTED_PASS      @2:ROLLBACK_TESTED @4:FORWARD_TESTED
pr-author           MODEL_UNSAFE  OBSERVED_UNSAFE  -

  pr-author: api@old writes rows lacking backfilled:orders.shipping_status after it was established
```

<sub>Output shortened: the origin and action columns and the coverage note are omitted.</sub>

In plain words: the order RolloutLab found passed in the lab, and rollback was tested after step 2 and roll
forward after step 4. The order from the pull request broke the rules in the lab: the old version of the API
kept writing orders without a shipping status after that field became required.

## What the verdicts mean

RolloutLab answers with a verdict, never with a plain "yes, safe". Only one verdict is a pass.

| Verdict | In plain words | Does CI pass? |
|---|---|---|
| `TESTED_PASS` | This order kept every rule in the model **and** in repeated lab runs, and the lab proved it can spot a broken order. Valid only for what was tested. | ✅ Yes (exit 0) |
| `OBSERVED_UNSAFE` | The lab saw a rule break while this order ran. | ❌ No (exit 3) |
| `MODEL_UNSAFE` | The model already shows a break, or no safe order exists within the search limits. | ❌ No (exit 3) |
| `NO_TESTED_PLAN` | Every candidate that ran in the lab broke; no order earned a pass. | ❌ No (exit 4) |
| `MODEL_ONLY` | Checked on paper (in the model) only; nothing ran in the lab. | ❌ No (exit 4) |
| `INCONCLUSIVE` | Not enough evidence to decide. The gaps are listed. | ❌ No (exit 4) |
| `UNSUPPORTED` | The release needs something the lab does not support, or the policy forbids it; nothing ran. | ❌ No (exit 4) |
| `INFRA_ERROR` | The lab itself failed; nothing was verified. Run it again. | ❌ No (exit 5) |

`UNKNOWN` is not a verdict of its own: it marks a fact RolloutLab could not establish (for example a database
version it has not been tested with). Anything that rests on an `UNKNOWN` fact can never become `TESTED_PASS`.
Recovery points have their own results (`ROLLBACK_TESTED`, `FORWARD_TESTED`, `RECOVERY_NOT_TESTED` and others).
The full list with exit codes is in [exit codes and verdicts](docs/reference/exit-codes.md).

## Quick start

You need Docker and Git. This runs the signed `0.1.2` release image against the fictional warehouse
example: the planned order earns `TESTED_PASS` and the order the pull request proposes is
`OBSERVED_UNSAFE`.

<!-- ci:run expect="Verdict TESTED_PASS" expect="OBSERVED_UNSAFE" -->
```bash
VERSION=0.1.2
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

## FAQ

<details>
<summary><b>Does RolloutLab touch my production system?</b></summary>

No. There is no deploy command and no production endpoint. RolloutLab starts its own throw-away copies
of your services and database in a lab with no network access to the outside, and deletes them afterwards.
Your real systems are never contacted.
</details>

<details>
<summary><b>Is it safe to run?</b></summary>

The lab runs on internal networks without internet access, and model output or imported files are never
executed as shell commands. The quick start mounts the Docker socket, which gives the container root-level
control of Docker on that machine: do this only on your own machine. A team installation can run labs on a
separate host without a Docker socket ([lab host guide](docs/guides/lab-host.md)). How threats are handled is
written down in the [threat model](docs/security/threat-model.md).
</details>

<details>
<summary><b>Does a TESTED_PASS mean the release is safe?</b></summary>

It means this order passed in the model and in repeated lab runs, for the exact versions, data shape,
traffic and lab that were tested. It is strong evidence, not a guarantee about production. RolloutLab
lists what the verdict covers and what it does not.
</details>

<details>
<summary><b>Do I need Kubernetes?</b></summary>

No. Docker on one machine is enough for the quick start and for full rehearsals. Kubernetes is optional:
a team can run RolloutLab with Helm and run labs inside a cluster (tested on kind in CI).
</details>

<details>
<summary><b>Does it use AI to decide?</b></summary>

No. Verdicts come from a deterministic model and from checks against the real lab database and services.
An optional AI helper can suggest things; it is off by default, and it can never approve or decide a verdict.
</details>

<details>
<summary><b>What does it cost?</b></summary>

Nothing. RolloutLab is open source under the Apache-2.0 licence and runs on your own hardware.
</details>

<details>
<summary><b>What if my database or broker is not listed?</b></summary>

RolloutLab reports it as `UNSUPPORTED` or as an `UNKNOWN` fact instead of guessing, and such a run cannot
earn a pass. The tested combinations are in the [compatibility matrix](docs/compatibility.md).
</details>

---

## For engineers

### Features

| | |
|---|---|
| **Bounded planner** | Rust search over a typed transition model (IR) of the release; ranks candidate orders |
| **Counterexamples** | The shortest action sequence that breaks an invariant, reduced and replayable |
| **Isolated lab** | Disposable containers of old and new versions on internal networks without egress, with version-directed workload and an oracle that checks invariants at every checkpoint |
| **Negative control** | The pull-request order must be observed unsafe before any candidate can be `TESTED_PASS` |
| **Faults** | Crash, timeout, proxy latency, stall, worker interruption, out-of-order delivery, network partition |
| **Recovery trials** | Rollback, reverse migration, roll forward and restore at declared checkpoints |
| **Signed bundles** | Rollout Plan Bundle with IR, plan, result, recovery evidence and checksums; `inspect`, `replay`, `gate` |
| **Strict CI gate** | Exit `0` only for a tested pass under your policy; GitHub and GitLab webhooks |
| **Interfaces** | [CLI](docs/reference/cli.md), REST `/v1` ([API reference](docs/reference/api.md)), web UI in English and Russian ([`apps/web`](apps/web)), [MCP server](docs/guides/mcp.md) where approval stays with people, [Python](sdk/python) and [TypeScript](sdk/typescript) SDKs, data-only [plugins](docs/guides/plugins.md) |
| **Team profile** | PostgreSQL metadata with point-in-time recovery, S3-compatible CAS, Helm chart, lab host over mTLS without a Docker socket |

### Supported stacks

Only what is listed in the [compatibility matrix](docs/compatibility.md) is tested; anything else is
`UNSUPPORTED` or an `UNKNOWN` lab note, never a pass.

| Area | Supported |
|---|---|
| Databases | PostgreSQL 16 and 17, MySQL 8 |
| Migrations | SQL (PostgreSQL DDL subset), declarative batched backfills, Liquibase (formatted SQL plugin), Flyway (versioned, repeatable, undo), Alembic (including merge revisions) |
| Message brokers | Kafka (KRaft, JSON and Avro events), RabbitMQ (default, direct, topic and fanout exchanges) |
| Caches | Redis-protocol caches, Memcached |
| API contracts | OpenAPI (HTTP/JSON), gRPC (`proto`, `protoset`; unary calls exercised) |
| Lab runtimes | Docker Engine (`compose-pg`, `compose-pg-rabbitmq`, `compose-pg-kafka`, `compose-mysql`); in-cluster labs on Kubernetes via Helm (tested on kind) |
| Reference apps | FastAPI, Go net/http with a RabbitMQ worker, Go Kafka worker, NestJS, NestJS RabbitMQ worker ([guide](docs/guides/reference-apps.md)) |

### Architecture

```mermaid
flowchart TB
    subgraph Clients
        CLI["CLI"]
        WEB["Web UI"]
        MCP["MCP server"]
        SDK["SDKs, webhooks"]
    end
    Clients --> API["REST API /v1<br/>(Go control plane)"]
    API --> META[("Metadata<br/>file or PostgreSQL")]
    API --> CAS[("Artifact store<br/>file or S3-compatible")]
    API --> WK["Worker<br/>campaigns"]
    WK --> PL["Planner (Rust)<br/>model, search,<br/>counterexamples"]
    WK --> LAB["Isolated lab<br/>Docker or Kubernetes namespace"]
    LAB --> OR{"Oracle<br/>invariants per checkpoint"}
    OR --> BUN["Signed bundle<br/>+ gate decision"]
```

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

Key decisions are recorded as [architecture decisions](docs/adr/README.md).
</details>

### Benchmark results

Measured numbers, with their scope. Details and raw results are in [benchmarks/README.md](benchmarks/README.md).

| What was measured | Result | Source |
|---|---|---|
| RolloutBench model level: unsafe orders wrongly accepted | **0 / 59** (a simple "migration order" linter: 9 / 59) | [benchmarks](benchmarks/README.md) |
| RolloutBench model level: feasible alternative found | **59 / 59**; controls correct 10 / 10 | [benchmarks](benchmarks/README.md) |
| RolloutBench lab v1: 74 lab campaigns on every certified runtime, store and broker | **74 / 74** as expected, **0** false `TESTED_PASS` | [lab results](benchmarks/lab/README.md) |
| Lab v1: alternatives found and lab-confirmed on the locked holdout | **9 / 9** (target 70%) | [lab results](benchmarks/lab/README.md) |
| Lab v1: replay from the signed bundle identical | **73 / 74** (target 95%; one IR digest mismatch with the same verdict, being fixed) | [lab results](benchmarks/lab/README.md) |
| Planner p95 on a 9 261-state model, 8 CPUs | **0.337 s** (target ≤ 5 s) | [reference host](docs/benchmarks/reference-host.md) |
| Lab setup of the warehouse example, 20 cached runs | median **3.4 s** (target ≤ 5 min) | [benchmarks](benchmarks/README.md) |
| Real open-source change (umami): upstream order vs planner order | `OBSERVED_UNSAFE` vs `TESTED_PASS` in the lab | [OSS scenarios](benchmarks/oss/README.md) |

The reference-host series ran on a Docker host pinned to 8 CPUs with 15.6 GiB of memory, below the 32 GiB
the specification names. In lab v1, event-channel and cache-shape breaks are checked at contract level only,
and the Kubernetes lab runtime is not part of the benchmark.

### Security and supply chain

- Every release is built by [`release.yml`](.github/workflows/release.yml) and signed **keyless** with
  Sigstore cosign; signatures are in the public Rekor log. The container image is signed by digest.
- Each release ships SPDX SBOMs for every archive, the source tree and the image, plus `SHA256SUMS`.
- SLSA build provenance is attached to the image (BuildKit) and, from 0.1.2 on, to every archive and
  `SHA256SUMS` (`gh attestation verify`). How to check all of this: [verifying a release](docs/guides/verify-release.md).
- CI runs secret scanning, a licence audit and SBOM checks ([supply-chain](.github/workflows/supply-chain.yml));
  actions are pinned by commit SHA. Third-party licences: [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
- Labs run on internal networks without egress; secrets can be read from files and rotated
  ([secrets guide](docs/guides/secrets.md)). Report vulnerabilities as described in [SECURITY.md](SECURITY.md).

### Development

Toolchains: Go 1.27, Rust 1.100, Python 3.13, Node 22, Docker and [just](https://just.systems).

```bash
just build        # planner, Go binaries, web UI
just test         # unit, property and contract tests
just test-lab     # lab tests with real containers
just lint
just spec-check   # requirements, traceability and repository consistency
```

Without native toolchains, use the pinned containers in `scripts/dev/`.

## Project status

**Stage: `0.1.2`, early public release, active development.** The core flow works end to end on the
reference project and on real open-source scenarios. There is no stable 1.0 release yet, and contracts may
still change.

**Requirements:** 98 in total — 73 verified, 23 implemented, 2 blocked, 0 accepted ([traceability](docs/specifications/traceability.yaml), `just spec-trace` prints the table).

*Verified* means every listed test exists and runs green in CI with no known gap; *implemented* means the
code exists but gaps remain or some tests run outside CI; *blocked* waits for an owner decision; *accepted*
needs a recorded approval ([docs/approvals](docs/approvals/README.md)), and none is recorded yet.

| Done | Still open |
|---|---|
| ✅ Planner, invariant checker and counterexamples | 🟡 Labs on a dedicated Kubernetes cluster (passing on kind in CI, including multi-node and node-loss drills) |
| ✅ Docker lab with PostgreSQL 16/17, MySQL 8, Kafka, RabbitMQ, Redis, Memcached, faults and recovery trials | 🟡 Independent security review (internal scans and triage only: [report](docs/security/internal-review-2026-12.md)) |
| ✅ SQL, Liquibase, Flyway and Alembic migrations; OpenAPI and gRPC contracts | 🟡 Owner approvals: no requirement is `accepted` yet |
| ✅ CLI, REST API, web UI (English and Russian), MCP, webhooks, SDKs, plugins | 🟡 Lab v1 replay determinism: 73 / 74 identical (the cause is fixed; the lab run is not repeated yet) |
| ✅ Team profile: PostgreSQL with point-in-time recovery, S3-compatible storage, Helm, lab host over mTLS | |
| ✅ Signed releases with SBOMs and build provenance on every archive (since 0.1.2); CI gate on Linux and Windows | |

Changes per release are in the [changelog](CHANGELOG.md).

## Documentation

| Use it | Understand it | Contribute |
|---|---|---|
| [Quick start](docs/guides/quickstart.md) | [Glossary](docs/reference/glossary.md) | [Contributing](CONTRIBUTING.md) |
| [Install from a release](docs/guides/install.md) | [Requirement traceability](docs/specifications/traceability.yaml) | [Code of conduct](CODE_OF_CONDUCT.md) |
| [Verify a release](docs/guides/verify-release.md) | [Architecture decisions](docs/adr/README.md) | [Security policy](SECURITY.md) |
| [CI integration](docs/guides/ci-integration.md) | [Threat model](docs/security/threat-model.md) | [Engineering rules](CONTRIBUTING.md#engineering-rules) |
| [Deployment](docs/guides/deployment.md) · [Lab host](docs/guides/lab-host.md) | [Compatibility](docs/compatibility.md) | [Changelog](CHANGELOG.md) |
| [Operations](docs/guides/operations.md) · [Upgrades](docs/operations/upgrade.md) · [PITR](docs/operations/pitr.md) | [Benchmarks](benchmarks/README.md) | |
| [Reference: CLI, API, configuration, exit codes](docs/reference/README.md) | [Support policy and EOL dates](docs/support-policy.md) | |

## Contributing

Start with [CONTRIBUTING.md](CONTRIBUTING.md). Every change references requirement IDs and keeps
[traceability](docs/specifications/traceability.yaml) consistent; `just spec-check` must pass. The same
[engineering rules](CONTRIBUTING.md#engineering-rules) apply to people and to AI coding agents.

## Licence

[Apache-2.0](LICENSE). The warehouse example and all fixture data are fictional.
