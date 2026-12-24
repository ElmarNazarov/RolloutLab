# Plan — 012 Metrics, fair queue, overload and alerts

1. `internal/metrics`: registry, exposition, cardinality limiter, campaign instruments.
2. `internal/campaign/queue.go`, `engine.go`, `slots.go`: fair claim order, backlog admission,
   queue stats, lease and budget metrics; `internal/policy/policy.go`: backlog limit.
3. `internal/api`: 429 problem with queue status (`openapi.yaml`); `internal/boot`: env and wiring;
   `internal/cli/serve.go`: `--metrics-listen`; `internal/storage/observe.go`: corruption counter;
   `ai/src/rolloutlab_ai/metrics.py`: textfile metrics.
4. `deploy/observability`: Compose profile, Prometheus config, alert rules and promtool tests, Grafana
   dashboard; Helm `templates/metrics.yaml`, `files/rolloutlab-alerts.yml`, values.
5. `benchmarks/load/fairness.js`, `scripts/bench/fairness.sh`, `scripts/bench/fairness-registries.sh`,
   kind step in `scripts/dev/kind-e2e.sh`.
6. CI job `observability`, deploy-config metrics renders; operations guide, benchmarks README,
   CHANGELOG, traceability (PR #23); Compose and kind results recorded (PR #30).

Failure model: backlog full → 429 RESOURCE_LIMIT with queue status, nothing stored; corrupt CAS read
→ error plus corruption counter; k6 threshold breach → failed run; promtool test failure → CI failure.
