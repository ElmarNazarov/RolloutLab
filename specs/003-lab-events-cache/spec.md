# 003 Lab events and caches (RL-FR-16, RL-FR-17, RL-T-15, RL-T-16, RL-FR-11, RL-NFR-12)

## Scenarios

1. **Kafka broker in the lab (`compose-pg-kafka`).** A topology broker whose image is `apache/kafka`
   (or `apache/kafka-native`) runs as a single-node KRaft broker (broker and controller in one process,
   replication factor 1, fixed cluster id). It runs as the image's non-root user, with a read-only root
   filesystem (configuration, logs and data directories are size-capped tmpfs mounts), no added
   capabilities and only on the internal lab network. Readiness is an answer of the broker API, not the
   process start. `compose-pg-kafka` becomes a lab runtime; a topology without such a broker under that
   profile yields an UNKNOWN lab note. Other Kafka-compatible images (bitnami, Confluent, Redpanda) stay
   UNKNOWN notes.
2. **Kafka publish and lag.** Workload publish actions are produced to the topic named by the channel
   (record key = payload key field when declared, else the event id; headers carry event class, event id
   and content type). Topics are created with the contract's partition count when absent. Depth is exact
   per partition: for every consumer group that consumes the topic (declared in reader contracts or
   observed committing offsets on it) lag = end offset - committed offset (a group without a commit lags
   by end - log start); the channel's depth is the largest group total; with no group at all every
   retained event is pending (end - log start). An unreadable offset is -1, never 0. Per-partition lags
   are recorded in the trace and in `queueLag` evidence.
3. **Exchanges (RabbitMQ).** An event contract may declare an exchange (`direct`, `topic` or
   `fanout`) with a writer routing key; reader contracts declare their queue and binding key. The lab
   declares the exchange, every reader queue (durable) and the bindings, publishes to the exchange with
   the writer's routing key for the event class, and the channel's depth is the sum of its bound queues.
   Without an exchange the channel stays a queue on the default exchange.
4. **Out-of-order delivery.** On channels whose contracts all allow out-of-order delivery
   (`outOfOrderAllowed`) each window's publish events of that channel are delivered with every adjacent
   pair swapped (deterministic for seed and step); the trace records `events.reordered`. Publish events
   are delivered sequentially in plan order on every channel, so delivery order is reproducible.
5. **Encodings.** An event contract declares `encoding` `json` (default) or `avro` with an inline Avro
   record schema (`avroSchema`) for the class it writes. Avro events are encoded with the Avro
   single-object encoding (magic `C3 01`, CRC-64-AVRO fingerprint, binary body) by a pure-Go library; no
   schema registry. A payload that does not fit the schema is an UNSUPPORTED publish outcome.
6. **Old-format corpus.** An event contract may name a corpus file (`corpus`, JSON lines, one payload of
   the class it writes per line) in the release. The corpus is replayed once, in the first window in which a
   new version of a reader of that channel is active, encoded with the writer's encoding; replayed events
   must be consumed (channel settles, `queueLag`). A declared corpus that was never replayed is UNSUPPORTED.
7. **Cache key convention and seeding.** A cache contract declares `keyPattern` (one `{...}`
   placeholder, e.g. `catalog:{id}`), `flags: true` when the channel holds feature flags (key = pattern
   with the flag name; values `1`/`0`) and `seed` entries (key and value of the shape it writes). Before
   the old revision starts, the lab writes the seed entries of old-version cache contracts, so old-shape
   entries coexist with new replicas (`cache.seeded`). Invalidation deletes the keys matching the pattern
   (default without a pattern: `<channel>` and `<channel>:*`). Flags are mirrored only to cache channels
   whose contract declares `flags`; there is no assumed key.
8. **Memcached.** A topology cache whose image is `memcached` is driven by the lab (text protocol from the
   worker to the cache container only; keys listed with `lru_crawler metadump`). Other caches stay UNKNOWN.

## Deny and edge cases

- `encoding: avro` without `avroSchema`, an invalid Avro schema, or a non-record schema: release rejected.
- Corpus file missing, outside the release, larger than 4 MiB or with a non-object line: release rejected
  (RESOURCE_LIMIT / INVALID_INPUT); more than 10 000 entries: RESOURCE_LIMIT.
- `keyPattern` without exactly one placeholder: schema error. More than 256 seed entries: schema error.
- Seed entries or flags with no driven cache in the lab: UNSUPPORTED (never PASS).
- Out-of-order is never injected on a channel where any contract omits `outOfOrderAllowed`.
- The Kafka client dials only the broker container (any advertised address maps to it); no proxy.
- Kafka offsets unreadable: depth -1 (queueLag INCONCLUSIVE), drain is an infrastructure error.

## Non-goals

- Schema registries, Confluent wire format, Protobuf; Avro schemas other than records; Avro corpus files.
- Kafka transactions, SASL/TLS, multi-broker clusters; RabbitMQ headers exchanges.
- Caches other than Redis-protocol and Memcached (remain UNKNOWN).
