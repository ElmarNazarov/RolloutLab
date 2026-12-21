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

## RL-NFR-02 — planner latency (`results/nfr02-planner-p95.json`)

`just bench-nfr02` (or `cargo test --release -p rolloutlab-planner --test nfr02_bench -- --ignored --nocapture`;
set `ROLLOUTLAB_NFR02_OUT` / `ROLLOUTLAB_NFR02_HOST` to write and label the result file).

Generated reference model: 4 services × 4 replicas, one expand and one contract migration per
service. The harness asserts the model size (≥ 1k states, ≥ 10k edges, not truncated) in the
normal test run, and asserts p95 ≤ 5 s over 20 runs in the ignored timing test.

Measured result (Linux container, 20 logical CPUs,
release build — **not** the 8 vCPU / 32 GiB reference host the requirement names):

* 9 261 states, 15 092 edges, exhaustive, `MODEL_CANDIDATES`
* p50 **0.187 s**, p95 **0.232 s**, max 0.249 s (target p95 ≤ 5 s)

A measurement on the reference host has not been recorded yet.

## Lab level

Lab-level cases run real containers on the isolated lab network (Go suites, `ROLLOUTLAB_TEST_DOCKER=1`):

| Case | Expected | Where |
|---|---|---|
| warehouse planned order | `TESTED_PASS`, two matching runs, rollback tested @2, forward @4 | `internal/campaign` `TestFullCampaignAndReplay` |
| warehouse PR author order | `OBSERVED_UNSAFE`, first failure after 3 steps, detected as negative control | same |
| legacy NULL rows without fallback | fails `shipping-status-complete` at final with the exact row class | `internal/rehearsal` |
| restore after contract | `RESTORE_TESTED_WITH_DECLARED_LOSS` (lists lost writes) | `internal/rehearsal` |
| fresh replay from bundle (no model) | identical IR digest, plan and verdict | `internal/campaign` |

## Real open-source scenarios (`oss/`)

Three schema changes from umami (MIT), miniflux (Apache-2.0) and supabase auth (MIT) at pinned
commits, with a go/no-go case on umami and a comparison with squawk, eugene, Atlas and pgroll on the
same migrations: see [oss/README.md](oss/README.md) and `results/oss-comparison.json`.

## Known gaps (honest status)

The specification asks for ≥ 60 curated **lab-level** campaigns across runtimes, brokers and
stores. v0 ships 60 model-level cases plus 5 lab-level cases on the Compose + PostgreSQL profile.
Event brokers (Kafka/RabbitMQ), caches and the Kubernetes lab runtime are not yet certified and
are reported as `UNSUPPORTED` rather than benchmarked.
