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

## Lab level

Lab-level cases run real containers on the isolated lab network (Go suites, `ROLLOUTLAB_TEST_DOCKER=1`):

| Case | Expected | Where |
|---|---|---|
| warehouse planned order | `TESTED_PASS`, two matching runs, rollback tested @2, forward @4 | `internal/campaign` `TestFullCampaignAndReplay` |
| warehouse PR author order | `OBSERVED_UNSAFE`, first failure after 3 steps, detected as negative control | same |
| legacy NULL rows without fallback | fails `shipping-status-complete` at final with the exact row class | `internal/rehearsal` |
| restore after contract | `RESTORE_TESTED_WITH_DECLARED_LOSS` (lists lost writes) | `internal/rehearsal` |
| fresh replay from bundle (no model) | identical IR digest, plan and verdict | `internal/campaign` |

## Known gaps (honest status)

The specification asks for ≥ 60 curated **lab-level** campaigns across runtimes, brokers and
stores. v0 ships 60 model-level cases plus 5 lab-level cases on the Compose + PostgreSQL profile.
Event brokers (Kafka/RabbitMQ), caches and the Kubernetes lab runtime are not yet certified and
are reported as `UNSUPPORTED` rather than benchmarked.
