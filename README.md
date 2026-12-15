# RolloutLab

**Rehearse a release rollout before it reaches anyone.** RolloutLab models a release (old and new
service versions, schema migrations, backfills, flags, event channels) as a state machine. It
searches for rollout orders whose every intermediate state keeps the approved invariants. It then
rehearses the best candidates and the order your pull request proposes in a disposable,
network-isolated local lab with real containers and a real database, and exports a signed,
replayable **Rollout Plan Bundle**.

RolloutLab never deploys anything. There is no production endpoint and no "safe" verdict: results
are qualified by evidence (`TESTED_PASS` for a tested candidate and profile, `MODEL_ONLY`,
`OBSERVED_UNSAFE`, `INCONCLUSIVE`, `NO_TESTED_PLAN`, …), and uncertainty is never reported as a pass.

```
$ rolloutlab rehearse --dir warehouse --spec release.yaml --approve
Verdict TESTED_PASS   negative control DETECTED:pr-author
CANDIDATE           ORIGIN    MODEL         LAB              RECOVERY                              ACTIONS
cand-01-b4a1541b *  model     MODEL_PASS    TESTED_PASS      @2:ROLLBACK_TESTED @4:FORWARD_TESTED  migrate:expand_orders → deploy:api → deploy:api → migrate:populate_shipping_status → migrate:remove_old_status
pr-author           supplied  MODEL_UNSAFE  OBSERVED_UNSAFE  -                                     migrate:expand_orders → migrate:populate_shipping_status → migrate:remove_old_status → deploy:api → deploy:api
  pr-author: api@old writes rows lacking backfilled:orders.shipping_status after it was established
Coverage: Evidence applies only to the listed versions, workload, fixture profile, invariants and lab runtime. It is not a production guarantee.
```

## What is in the box

| Component | Where | Language |
|---|---|---|
| Transition IR, bounded planner, invariant checker, counterexample reducer, solver protocol | `crates/` | Rust |
| Control plane: releases, inventory, IR compiler, lab launcher, workload, oracle, backfill, recovery trials, campaigns, signed bundles, REST, CLI, MCP, webhooks, operator, plugins | `internal/`, `cmd/` | Go |
| Web UI (English / Russian, keyboard accessible) | `apps/web` | TypeScript / Next.js |
| Optional AI suggestions (provider off by default, redaction, injection-safe) | `ai/` | Python |
| SDKs | `sdk/python`, `sdk/typescript` | Python, TypeScript |
| JSON Schemas of every public contract | `schemas/` | JSON Schema 2020-12 |
| Reference project (fictional warehouse) and reference plugin | `examples/` | — |
| RolloutBench | `benchmarks/` | — |
| Docker image, Compose, Helm chart, kind profile | `deploy/` | — |

## Quick start (local, Docker)

```bash
docker build -f deploy/docker/Dockerfile -t rolloutlab/rolloutlab:dev .
# The example declares three images; `release pin` records their local digests, so build/pull them
# first on the host (the runtime image has no docker CLI). `just example-images` does the same.
docker build -t rolloutlab-example/warehouse-api:v1 examples/warehouse/app/v1
docker build -t rolloutlab-example/warehouse-api:v2 examples/warehouse/app/v2
docker pull postgres:17.6-bookworm
docker run --rm --user 0 -v /var/run/docker.sock:/var/run/docker.sock --entrypoint sh rolloutlab/rolloutlab:dev -c '
  cd /tmp && rolloutlab init wh && rolloutlab release pin --dir wh &&
  rolloutlab rehearse --dir wh --spec release.yaml --approve'
```

The lab worker drives the local Docker engine and attaches itself to *internal* lab networks (no
egress, no published ports). Mounting the Docker socket is root-equivalent: do this only on your
own machine with your own repositories. See [docs/guides/quickstart.md](docs/guides/quickstart.md)
for the step-by-step flow (inspect, plan, approve, rehearse, export, replay, gate) and
[docs/guides/deployment.md](docs/guides/deployment.md) for Compose and Helm.

## Interfaces

* **CLI** `rolloutlab` — `init, doctor, release inspect|pin, plan, rehearse, approve, status, matrix,
  recover-check, recovery-trials, cancel, export, inspect, replay, gate, report, token create|list|revoke [--user], plugin, serve, worker, mcp`.
  Exit codes: `0` ok, `2` policy/validation/approval, `3` unsafe, `4` inconclusive, `5` infrastructure, `130` cancelled.
* **REST** `/v1/...` — [internal/api/openapi.yaml](internal/api/openapi.yaml); problem+json errors,
  idempotency keys, SSE events, per-entity authorization.
* **MCP** — stdio (`rolloutlab mcp`) and Streamable HTTP (`/mcp`); ten scoped tools, no approval tool
  ([docs/guides/mcp.md](docs/guides/mcp.md)).
* **CI** — GitHub/GitLab webhooks and a strict gate ([docs/guides/ci-integration.md](docs/guides/ci-integration.md)).
* **SDKs** — Python and TypeScript clients validated against the OpenAPI document.
* **Plugins** — declarative migration adapters ([docs/guides/plugins.md](docs/guides/plugins.md)).

## Development

Toolchains: Go 1.27, Rust 1.100, Python 3.13, Node 22, Docker. With [just](https://just.systems):

```bash
just build        # planner, Go binaries, web UI
just test         # Rust, Go, Python, TypeScript unit/property/contract tests
just test-lab     # Docker lab tests (real containers, isolated networks)
just lint
just spec-check   # requirements ↔ traceability ↔ repository
just bench        # RolloutBench model-level suite
```

Hosts without native toolchains can use the pinned containers in `scripts/dev/` (`go.sh`, `rust.sh`).

## Status and honesty

This is release `0.1.0-dev`, built against the Master specification
([docs/specifications/technical-specification.md](docs/specifications/technical-specification.md)).
Every requirement is traced in [docs/specifications/traceability.yaml](docs/specifications/traceability.yaml)
with its status; partial requirements list their gaps there (for example: event brokers and caches
are modeled but not run in the lab, the Kubernetes lab runner is manifest-level, no load or restore
drills have been measured). Performance numbers in the specification are targets, not measurements.

## License

Apache-2.0. The warehouse example and all fixture data are fictional.
