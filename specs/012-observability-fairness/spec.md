# 012 Metrics, fair queue, overload and alerts (RL-NFR-08)

Backfilled after delivery from PR #23; SD-03 asks for this folder before coding.

## Problem

Workers claimed queued campaigns oldest first, so one noisy project could starve the others; a
project could queue without bound; operators had no metrics or alerts for the queue, leases,
budgets or artifact integrity. RL-NFR-08 asks for 20 small admitted jobs on a documented cluster
with a fair queue, overload that returns the budget status, measured and not promised; RL-FR-34
asks for operational alerts (technical specification §13, private). PR #30 later recorded the fairness measurement on the
Compose install and on the kind cluster.

## Requirements

- RL-NFR-08: fair claim order across projects (fewest running, least recently served,
  longest-waiting; FIFO per project); per-project backlog limit refused with 429 RESOURCE_LIMIT
  carrying the queue status and Retry-After; k6 fairness run with results recorded.
- RL-FR-34: Prometheus metrics for queue, admission, leases, budgets, artifact integrity and model
  calls; alert rules with promtool tests; Grafana dashboard; Helm ServiceMonitor and PrometheusRule.
- RL-NFR-10: lease acquisitions, expiries, steals, losses and poison campaigns are counted.

## Acceptance scenarios

1. **Fair claim.** Given queued campaigns in several projects, when a worker claims, then the project
   with fewer running campaigns goes first; among equals the least recently served, then the
   longest-waiting; FIFO inside a project.
2. **Overload.** Given a project with `ROLLOUTLAB_MAX_QUEUED_PER_PROJECT` campaigns waiting for a
   worker (default 20), when another is submitted, then the API answers 429 RESOURCE_LIMIT with
   queued, queueLimit, running, retryAfterSeconds and Retry-After, and nothing is stored.
3. **Metrics.** Given `serve` / `worker --metrics-listen`, when scraped, then the text format
   exposes the campaign instruments with bounded project labels; `rolloutlab-ai --metrics-file`
   writes model-call metrics.
4. **Alerts.** Given the alert rules, when promtool runs the unit tests in CI, then every rule fires
   on its test series; the Helm chart ships the same rules file.
5. **Fairness load.** Given `benchmarks/load/fairness.js` (20 campaigns over 4 projects and a
   30-submission burst into a fifth), when run against the Compose install and the kind cluster, then
   all admitted campaigns complete, per-project waits and Jain's index are recorded and every
   refusal is a 429 carrying the queue status.

## Deny and edge cases

- The backlog counts only campaigns waiting for a worker, not running ones.
- Project label cardinality is bounded; a wrong label count or a duplicate family panics in tests.
- A CAS read failing its digest is counted as artifact corruption (file and S3 CAS).
- Metrics listeners stay outside lab networks; the Helm metrics toggles refuse to render without
  `metrics.enabled`.
- The k6 thresholds fail the run when an admitted campaign does not complete, a request fails or no
  429 appears in the burst.

## Non-goals

- A global cross-replica admission counter (the limit is serialised per project in one process).
- Autoscaling workers; certifying fairness on a non-kind cluster.
