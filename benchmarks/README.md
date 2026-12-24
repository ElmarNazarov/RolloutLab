# RolloutBench

RolloutBench measures what RolloutLab claims, at the scope where it claims it. Results are
committed under `results/` with engine version and timing; failed cases are never dropped from
the denominator without a new benchmark version.

## v0 — model level (`rolloutbench-model-v0.json`)

`cargo run --release -p rolloutlab-planner --bin rolloutbench` (or `just bench`).

| Family | Cases | Ground truth | Expected |
|---|---|---|---|
| A: supplied rollout orders for expand → deploy×2 → backfill → contract, 3 schema variants | 60 (59 unsafe, 1 safe) | independent expand/contract rule, not the planner | unsafe orders are never `MODEL_PASS`; the planner proposes the feasible alternative |
| C: controls — state budget (4), depth budget (3), single destructive rename (3) | 10 | by construction | `INCONCLUSIVE` for truncation, `NO_MODEL_PLAN` + code-change proposal for rename |

Baseline at the same evidence scope: a "declared migration order" linter that accepts any order
whose migrations appear in phase order, ignoring the mixed-version window.

Current result (fixed seed 10482, 70 cases, locked holdout of 17 ids listed in the JSON):

* false `MODEL_PASS` on unsafe orders: **0 / 59**
* feasible alternative found: **59 / 59**
* controls correct: **10 / 10**
* baseline false passes: **9 / 59** (orders that keep migration order but deploy too late)

## RL-NFR-08 — fair queue and overload (`load/fairness.js`)

k6 script (pinned `grafana/k6` image): 20 model-mode campaigns submitted at once, round-robin over 4
projects, plus a noisy project that bursts 30 submissions beyond its backlog limit. It reports
per-project queue wait (QUEUED → first stage, from each campaign's history), Jain's fairness index
over the projects' mean waits, and the overload behaviour (every refusal must be 429
`RESOURCE_LIMIT` with the queue fields and `Retry-After`). Thresholds: all admitted campaigns
complete, no failed request, at least one 429 in the burst.

* Compose reference install: `scripts/bench/fairness.sh` → `results/fairness.json` and
  `results/fairness-metrics.prom`. Run `compose-20261222T162743Z` (PostgreSQL metadata, one in-process
  worker, 20 logical CPUs): 20/20 admitted campaigns completed, mean queue wait 0.64–0.74 s per fair
  project (Jain's index 0.997, max/min 1.16), the noisy project's 21 admitted campaigns waited 1.2 s on
  average, 9 of its 30 burst submissions were refused with 429, every refusal carrying the queue status.
* kind: last step of `scripts/dev/kind-e2e.sh` → `results/fairness-kind.json` and the API and worker
  `/metrics` snapshots (CI artifact `fairness-kind` of workflow run 51043144428, run
  `kind-20261222T112735Z`: Helm chart, 3 nodes, 1 API and 1 worker pod): 20/20 completed, mean queue
  wait 0.29–0.34 s per fair project (Jain's index 0.995, max/min 1.19), 9 of 30 burst submissions
  refused with 429 carrying the queue status.
* Historical, superseded by the two runs above and no longer cited as evidence:
  `results/fairness-local-filestore.json` (and its `/metrics` snapshot): one
  `rolloutlab serve --worker` process on the file store (no PostgreSQL, no lab, one worker) in a
  Linux container with 20 logical CPUs — **not** the Compose profile and not a cluster:
  20/20 admitted campaigns completed, mean queue wait 1.6–1.9 s per project (Jain's index 0.995),
  the noisy project's 21 admitted campaigns waited 3.8 s on average, and 9 of its 30 burst
  submissions were refused with 429, every refusal carrying the queue status.

## RL-NFR-02 — planner latency (`results/nfr02-planner-p95.json`)

`just bench-nfr02` (or `cargo test --release -p rolloutlab-planner --test nfr02_bench -- --ignored --nocapture`;
set `ROLLOUTLAB_NFR02_OUT` / `ROLLOUTLAB_NFR02_HOST` to write and label the result file).

Generated reference model: 4 services × 4 replicas, one expand and one contract migration per
service. The harness asserts the model size (≥ 1k states, ≥ 10k edges, not truncated) in the
normal test run, and asserts p95 ≤ 5 s over 20 runs in the ignored timing test.

Measured result (Linux container, 20 logical CPUs, unpinned,
release build — **not** the 8 vCPU / 32 GiB reference host the requirement names):

* 9 261 states, 15 092 edges, exhaustive, `MODEL_CANDIDATES`
* p50 **0.205 s**, p95 **0.270 s**, max 0.436 s (target p95 ≤ 5 s)

## Reference-host series — RL-NFR-02 and RL-NFR-04 (`results/reference-host.json`)

`scripts/bench/reference-host.sh [planner|lab|all]` emulates the 8 vCPU / 32 GiB reference host on a
bigger Docker host: each series runs in a container pinned to 8 CPUs (`--cpuset-cpus=0-7 --cpus=8`)
with the memory limit at the Docker VM maximum, and lab containers are pinned to the same CPUs. It
records the hardware the containers see, keeps the raw samples and renders
[docs/benchmarks/reference-host.md](../docs/benchmarks/reference-host.md) from the JSON
(`scripts/bench/benchstats.py`, tests in `scripts/bench/test_benchstats.py`).

* planner (RL-NFR-02): 20 fresh processes × 20 `plan()` calls; the first call of each process is
  the cold sample. Measured 8-CPU result: p95 **0.337 s** over 400 calls, cold p95
  **0.402 s** (20 processes), max 0.432 s. Memory was capped at
  16 767 426 560 bytes (15.6 GiB, the Docker VM maximum), below the reference 32 GiB.
* lab (RL-NFR-04): 20 cached setups of `examples/warehouse` through the rehearsal lab launcher,
  timed from the request to `lab.ready` (`TestReferenceLabSetupSeries`). Needs the Docker socket.
  Measured 2026-12-22: 20 runs, 0 failed, median **3.365 s** (p95 6.674 s, max 7.927 s), target
  median ≤ 5 min met.

## Lab level

Lab-level cases run real containers on the isolated lab network (Go suites, `ROLLOUTLAB_TEST_DOCKER=1`):

| Case | Expected | Where |
|---|---|---|
| warehouse planned order | `TESTED_PASS`, two matching runs, rollback tested @2, forward @4 | `internal/campaign` `TestFullCampaignAndReplay` |
| warehouse PR author order | `OBSERVED_UNSAFE`, first failure after 3 steps, detected as negative control | same |
| legacy NULL rows without fallback | fails `shipping-status-complete` at final with the exact row class | `internal/rehearsal` |
| restore after contract | `RESTORE_TESTED_WITH_DECLARED_LOSS` (lists lost writes) | `internal/rehearsal` |
| fresh replay from bundle (no model) | identical IR digest, plan and verdict | `internal/campaign` |

## v1 — lab level (`lab/`)

74 generated lab campaigns (32 unsafe, 27 with a feasible alternative, 15 controls) over every
certified lab runtime (compose-pg, compose-pg-rabbitmq, compose-pg-kafka, compose-mysql), store
(PostgreSQL 16 and 17, MySQL 8, Redis, Memcached) and broker (RabbitMQ, Kafka), with expected
outcomes and a 24-case holdout commitment recorded in `lab/manifest.json` before any run, the
squawk, PR-author and model-on/off arms, replay from signed bundles and harness-computed metrics:
see [lab/README.md](lab/README.md). Run with `just bench-lab` (Docker socket, resumable, about
10–16 hours). No lab result is recorded yet.

## Real open-source scenarios (`oss/`)

Three schema changes from umami (MIT), miniflux (Apache-2.0) and supabase auth (MIT) at pinned
commits, with a go/no-go case on umami and a comparison with squawk, eugene, Atlas and pgroll on the
same migrations: see [oss/README.md](oss/README.md) and `results/oss-comparison.json`.

## Known gaps (honest status)

The specification asks for ≥ 60 curated **lab-level** campaigns across runtimes, brokers and
stores. v0 ships 60 model-level cases plus 5 lab-level cases on the Compose + PostgreSQL profile.
The lab-level v1 harness and its 74-case catalogue (`lab/`) have run: Results of the 2026-12-22 run on the 0.1.1 catalogue (`benchmarks/results/lab/rolloutbench-lab-v1.json`, 5699 s): 74/74 campaigns as expected, 0 false `TESTED_PASS`, holdout alternatives found and lab-confirmed 9/9 (target 70%), replay from the signed bundle identical 73/74 (target 95%; one IR digest mismatch with the same verdict, an intermittent nondeterminism being fixed; the earlier run on the 0.1.0 catalogue replayed 74/74), PR-author order observed unsafe in the lab on 49 cases, positive and negative campaigns on every runtime, store and broker. squawk flagged all 13 PostgreSQL controls and proposed no order; the model-on arm is `NOT_RUN`.
In v1, event-channel and cache-shape breaks are
contract-level only (the reference apps do not exercise them), so the lab cannot observe those
negatives; the Kubernetes lab runtime is not part of the benchmark.
