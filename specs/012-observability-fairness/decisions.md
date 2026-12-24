# Decisions — 012 Metrics, fair queue, overload and alerts

- D1 (reversible): `internal/metrics` is a small dependency-free text-format registry instead of the
  Prometheus client library (fewer dependencies, RL-NFR-19 audit surface), with bounded project labels.
- D2 (reversible): claim order is fewest running, then least recently served, then longest-waiting
  queue; FIFO per project. Round robin between equal running counts keeps a single worker alternating.
- D3 (reversible): overload is refused at admission (429 RESOURCE_LIMIT, Retry-After) instead of
  queueing without bound; default backlog 20 per project.
- D4 (reversible): counters behind alerts are pre-created at 0 so `increase()` sees the first event.
- D5 (reversible): Prometheus v3.17.0, Grafana 13.4.1 and grafana/k6 2.4.0 are pinned by digest; the
  chart's rules file must equal `deploy/observability`'s (checked in CI).
- D6: queue and leases live in the durable campaign engine
  ([ADR 0003](../../docs/adr/0003-durable-campaigns-without-workflow-engine.md),
  [RFC 0001](../../docs/rfcs/0001-durable-campaigns-instead-of-temporal.md)).
- D7 (awaiting owner): a several-worker run on a dedicated non-kind cluster needs owner-provided
  infrastructure.
- D0 (ADR 0010): this folder uses the local Spec Kit templates
  ([ADR 0010](../../docs/adr/0010-local-spec-kit-templates.md)) and was backfilled after delivery.
