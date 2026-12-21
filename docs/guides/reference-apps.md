# Reference apps

RolloutLab ships one fictional warehouse release implemented on three stacks (support matrix, App row;
RL-FR-04, RL-FR-12, RL-FR-16). All three move `orders.status` to `orders.shipping_status` with the same
migrations, contracts, invariants and workload, so their plans and lab results are comparable.

| Project | Stack | Services | Lab runtime |
|---|---|---|---|
| `examples/warehouse` | FastAPI (Python 3.12) | `api` | `compose-pg` |
| `examples/warehouse-go` | Go 1.27 `net/http` + RabbitMQ worker (`amqp091-go`) | `api`, `worker` | `compose-pg-rabbitmq` |
| `examples/warehouse-nestjs` | NestJS 11 (Node 22, TypeScript) | `api` | `compose-pg` |

Kafka workers are not part of the reference set: the lab has no Kafka broker (`compose-pg-kafka` is
`UNSUPPORTED`). The inventory still recognises Kafka producers and consumers (model only).

## Layout of a reference project

- `app/v1`, `app/v2` (and `worker/v1`, `worker/v2` for Go): sources and a `Dockerfile` per revision.
  Base images are pinned by tag, dependencies by `go.sum` / `package-lock.json`; processes run as uid 10001.
- `openapi/orders-v1.yaml`, `openapi/orders-v2.yaml`: the OpenAPI 3.1 documents of the API.
- `contracts/`: approved expectations in the RolloutLab contract format (`orders-api-v*`; for Go also
  `orders-events-v*`, the worker's `orders.created` consumer contract with duplicates allowed).
- `db/`, `migrations/`: baseline schema, fixture profile, expand / contract SQL and the declarative backfill.
- `deploy/compose.v1.yaml`, `deploy/compose.v2.yaml`: topology input (never run verbatim by the lab).
- `invariants/`, `policies/`, `workloads/`, `release.yaml`, `rolloutlab.yaml`.

## Rehearse a reference release

```bash
just reference-images            # builds rolloutlab-example/warehouse-{go,nestjs}-* images, pulls postgres and rabbitmq
rolloutlab release pin --dir examples/warehouse-go        # records image digests in rolloutlab.lock.json
rolloutlab plan --dir examples/warehouse-go --spec release.yaml --approve
```

The planner returns `expand -> deploy api x2 -> deploy worker -> backfill -> contract` for the Go project and
`expand -> deploy api x2 -> backfill -> contract` for NestJS, and refutes the pull request's migrate-first
order (`MODEL_UNSAFE`). In the lab the Go worker consumes `OrderCreated.v1` events that the workload publishes
on `orders.created` (the workload stands in for the upstream producer); duplicate deliveries are harmless
because the worker inserts with `ON CONFLICT (id) DO NOTHING`.

## What the inventory reads from source

The inventory scans the `sourcePaths` of every service version (RL-FR-04, RL-FR-10):

- **SQL** in string literals (Python, Go, TypeScript and more) for column-level reads and writes.
- **HTTP routes**: FastAPI decorators, Go `ServeMux` patterns (`"GET /orders/{id}"`, plain paths) and
  chi/gin/echo-style helpers, NestJS `@Controller` + `@Get`/`@Post`/... decorators, Express `app.get(...)`.
- **Messaging**: RabbitMQ (`amqp091-go` publish/consume, `amqplib` `sendToQueue`/`publish`/`consume`, `pika`
  `basic_publish`/`basic_consume`), Kafka (`kafka-go`, `confluent-kafka-go`, `kafkajs`, `kafka-python`) and
  NestJS microservices (`@EventPattern`, `@MessagePattern`, `client.emit`/`send`). Names may be literals or
  string constants of the same file.

Each fact carries `path@commit:line`. The inventory reports, as unknowns that turn a lab pass into
`INCONCLUSIVE`:

| Subject | When |
|---|---|
| `api:<service>@<version>` | a route not declared in the release's API contract, a declared route not found in source, or no recognised route at all |
| `event:<service>@<version>` | a producer or consumer without an event contract for that channel and direction |
| `source:<service>@<version>` | a non-literal route or channel name, an unresolved `APIRouter` prefix, a publish through a non-default exchange |

The declared health endpoint (`rolloutlab.io/health`) is not a contract route. Routes and channels added or
removed between versions appear as `api` / `event` changes linked to the source line.

## Adding your own service

Keep route and queue names literal (or same-file constants), declare an API contract per revision and an
event contract per channel, and label the topology (`rolloutlab.io/kind`, `rolloutlab.io/port`,
`rolloutlab.io/health`, `rolloutlab.io/role: worker` for consumers). Workers need a port and health path
too: the lab probes every replica under test over HTTP and refuses a portless one (`UNSUPPORTED`). The Go
worker answers `/healthz` on port 8081 only while its queue consumer is subscribed. Open one database connection per
request or event, or make the pool survive terminated sessions: the lab restores snapshots between steps.
