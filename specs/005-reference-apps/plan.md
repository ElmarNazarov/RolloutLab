# Plan

1. `internal/inventory/surface.go`: `ScanSurface` (routes, producers/consumers, dynamic registrations) and
   `NormalizeRoutePath`; line numbers through a newline index (linear in file size).
2. `internal/inventory/surface_check.go`: compare the surface with API/event contracts, add `api:`, `event:`,
   `source:` unknowns and source-level `api` / `event` changes; `VersionUsage.Routes` and `.Messaging`.
3. `examples/warehouse-go`: Go net/http API v1/v2 and RabbitMQ worker v1/v2 (own Go modules), Dockerfiles,
   OpenAPI 3.1 documents, contracts, migrations, workload with a publish actor, compose topology with a
   RabbitMQ broker, release on `compose-pg-rabbitmq`.
4. `examples/warehouse-nestjs`: NestJS API v1/v2 (package-lock pinned), Dockerfiles, OpenAPI, contracts,
   migrations, workload, release on `compose-pg`.
5. Tests: surface unit tests, contract checks, reference inventories, lab manifests, IR, planner, Docker
   rehearsals (written, run centrally).
6. `justfile` `reference-images`; `docs/guides/reference-apps.md`; `docs/compatibility.md`; traceability.
7. Worker variants: `examples/warehouse-go-kafka` (franz-go), `examples/warehouse-nestjs-worker` (amqplib);
   franz-go recognition in `surface.go`; `examples/modules.tar.gz` and `rolloutlab init --example`.

Failure model: unrecognised or non-literal surface -> unknown (gap), never pass; contract/source mismatch ->
unknown; Kafka runs in `compose-pg-kafka` (specs/003-lab-events-cache); an unknown example or an existing
registry at init -> refused, nothing overwritten.
