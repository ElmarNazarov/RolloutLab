# Decisions

- D1 (reversible): one project per stack (`examples/warehouse-go`, `examples/warehouse-nestjs`) with its
  own topology, images and release, instead of extra releases in `examples/warehouse`: a project has one
  topology, and the worker and broker would otherwise run as out-of-scope services in the FastAPI release.
- D2: the Go project's release covers the API and the worker in `compose-pg-rabbitmq`; the worker consumes
  `OrderCreated.v1` from `orders.created` (default exchange, durable queue, the lab's declaration
  arguments). The workload stands in for the upstream producer (no in-scope writer, RL-FR-16).
- D3: the worker is idempotent (`INSERT ... ON CONFLICT (id) DO NOTHING`) because the event contract allows
  duplicates; a failed write is requeued, a malformed event is rejected without requeue.
- D4: reference apps open one database connection per request/event, like the FastAPI app: the lab
  terminates sessions when it restores snapshots.
- D5: base images are pinned by exact tag like the FastAPI image (`golang:1.27.5-bookworm`,
  `debian:12.12-slim`, `node:22.21.1-bookworm-slim`); dependencies are pinned by `go.sum` and
  `package-lock.json`; the processes run as uid 10001.
- D6: Kafka is not added to the lab here (owner scope of RL-FR-16); the inventory recognises Kafka clients so
  a Kafka project gets channel facts and `event:` unknowns instead of silence.
- D7: route facts are compared with the API contracts listed in the release (as for API change
  classification); channel facts with event contracts that are listed in the release or approved.
- D8: source surface unknowns use the `api:`, `event:` and `source:` subjects, which the compiler reports as
  coverage gaps (not model unknowns about a service version): they block a tested pass without changing the
  planner's state space.
- D10: readiness of a worker is HTTP like any replica under test: the Go worker serves `/healthz` on 8081, 200
  only while subscribed to its queue. The lab refuses an in-scope service or worker without `rolloutlab.io/port`
  at manifest build (`UNSUPPORTED`, RL-FR-11) instead of probing `host:0` until the deadline; process-running
  readiness for portless workers is not added.
- D9: `just reference-images` builds the six reference images; `just example-images` (used by `test-lab`) is
  unchanged, so the existing lab suite does not depend on network access for npm or Go modules. The new Docker
  rehearsals skip when the images are missing.
