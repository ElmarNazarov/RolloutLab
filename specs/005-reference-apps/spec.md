# 005 Reference apps (RL-FR-04, RL-FR-10, RL-FR-12, RL-FR-16, RL-FR-08, RL-FR-29)

The support matrix (technical specification §2 (private), App row) names reference FastAPI, Go HTTP and NestJS services and
workers consuming Kafka/RabbitMQ. Until now only the FastAPI warehouse existed. This feature adds a
Go net/http service with a RabbitMQ worker and a NestJS service with the same domain and the same
rollout scenario, and teaches the inventory to read their sources.

## Scenarios

1. **Same scenario, three stacks.** `examples/warehouse` (FastAPI), `examples/warehouse-go`
   (Go net/http API + RabbitMQ worker) and `examples/warehouse-nestjs` (NestJS API) move
   `orders.status` to `orders.shipping_status` with the same expand / backfill / contract
   migrations, API contracts, invariants and workload. Revision v1 reads and writes `status`,
   revision v2 only `shipping_status`; the API response field changes from `status` to
   `shippingStatus`.
2. **Planner.** For each reference project the planner returns the expand, roll, backfill, contract
   order (the Go worker rolls with the API, before the backfill) and refutes the pull request's
   migrate-first order (`MODEL_UNSAFE` with a counterexample).
3. **Lab.** The planned order passes in the Docker lab with old and new replicas serving the
   workload; the migrate-first order is an observed failure. The Go project runs in
   `compose-pg-rabbitmq`: the workload publishes `OrderCreated.v1` events (duplicates allowed by
   the contract) that old and new workers consume.
4. **Inventory.** Routes are recognised in FastAPI, Go net/http (Go 1.22 method patterns, plain paths,
   chi/gin/echo-style helpers), NestJS (`@Controller` prefix joined with method decorators) and
   Express sources; message producers and consumers in RabbitMQ (amqp091-go, amqplib, pika), Kafka
   (kafka-go, confluent-kafka-go, kafkajs, kafka-python) and NestJS microservice code. SQL in Go and
   TypeScript string literals is analysed by the existing column-level scanner. Every fact carries
   `path@commit:line` provenance.

5. **Worker variants.** `examples/warehouse-go-kafka` runs the Go API with a franz-go worker in
   `compose-pg-kafka`: consumer group `warehouse-worker`, a three-partition topic keyed by order id, JSON
   payloads, offsets committed only after the idempotent insert, a `queueLag` invariant (max 0).
   `examples/warehouse-nestjs-worker` runs the NestJS API with a NestJS amqplib worker in
   `compose-pg-rabbitmq` (manual acks, readiness on 8081). Both plan to expand, roll API and worker,
   backfill, contract and refute the migrate-first order.
6. **Init.** `rolloutlab init --example <name>` creates any reference project offline (`warehouse`,
   `warehouse-go`, `warehouse-go-kafka`, `warehouse-nestjs`, `warehouse-nestjs-worker`, `grpc-orders`) and
   prints the build commands of the images it declares. Projects with nested Go modules are embedded as a
   deterministic archive that a test keeps equal to the source tree.

## Deny and edge cases

- A source route that no API contract of that version declares, or a declared route not found in a
  source where routes were recognised: `api:<service>@<version>` unknown.
- An HTTP service with an API contract whose source shows no recognised route (unsupported
  framework): `api:` unknown; the route coverage is never assumed.
- A producer or consumer without an event contract for that channel, version and direction:
  `event:<service>@<version>` unknown.
- A route or channel name that is not a literal or a same-file string constant, an unresolved
  FastAPI `APIRouter` prefix, a RabbitMQ publish through a non-default exchange:
  `source:<service>@<version>` unknown (the exchange routing is not modelled, RL-FR-16).
- The declared health endpoint (`rolloutlab.io/health`) is probed by the lab and is not a contract
  route.
- Path parameter names (`{id}`, `{order_id}`, `:id`) and a trailing slash do not count as route
  changes.
- Messaging calls count only in files that import a messaging client.
- All these unknowns are coverage gaps: they turn a lab pass into `INCONCLUSIVE`, never into a pass.
- `init --example` with an unknown name, or into a directory that already holds a registry or any of the
  example's files: refused (exit 2); nothing is overwritten. Archive entries that are not regular files
  with clean relative paths, or exceed the size caps, are refused.

## Non-goals

- Avro payloads for the reference Kafka worker: the producer is outside the project and only a writer
  contract declares an encoding.
- Resolving cross-file constants, router composition (`include_router`, NestJS `RouterModule`
  prefixes, global prefixes) or OpenAPI import; the approved contract stays the expectation.
- gRPC (technical specification §2 (private), API row).
