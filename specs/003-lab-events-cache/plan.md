# Plan

1. Contract schema and `releases.ChannelContract`: `encoding`, `avroSchema`, `exchange`, `routingKey`,
   `queue`, `bindingKey`, `consumerGroup`, `partitions`, `keyField`, `corpus`; cache `keyPattern`,
   `flags`, `seed`. Registry validation: Avro schema parses, corpus file readable and bounded.
2. Inventory: `ChannelUse` carries the new fields from approved contracts.
3. Workload: Avro/JSON codec (`internal/workload/codec.go`), `Event.ContentType`/`Key`, sequential
   in-order publish lane in `Runner.Run`, `Request.Reordered`/`Corpus`.
4. Lab: engines `kafka` and `memcached` (manifest schema, Build, container spec, readiness);
   `EventBroker` and `CacheEngine` interfaces; Kafka driver (franz-go, exact offsets); RabbitMQ
   exchanges/bindings; Memcached driver; key patterns.
5. Rehearsal: channel topology from inventory, broker selection by engine, out-of-order shaping, corpus
   replay, cache seeding, flag mirroring per contract, invalidation by pattern, `compose-pg-kafka` note.
6. Oracle: `Observations.Partitions`, per-partition evidence in `queueLag`.
7. Campaign/app: `compose-pg-kafka` lab runtime; capabilities.
8. Docs: ADR 0008, compatibility, traceability RL-FR-16, RL-FR-17, RL-T-15, RL-T-16.

Failure model: broker/cache unreachable -> infrastructure error; depth unreadable -> -1 (INCONCLUSIVE);
undeliverable encoding -> UNSUPPORTED outcome; corpus never replayed or seeds without cache -> UNSUPPORTED.
