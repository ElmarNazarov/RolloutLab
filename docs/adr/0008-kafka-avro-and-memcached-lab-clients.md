# 0008 Kafka, Avro and Memcached clients in the lab driver

Status: accepted (RL-FR-16, RL-FR-17, RL-FR-11, SD-05)

**Context.** The lab must deliver events to a real Kafka broker with exact per-partition lag, encode
Avro payloads without a schema registry and drive a Memcached cache. The RabbitMQ and Redis drivers use
the engine's own CLI inside its container, but Kafka CLI tools start a JVM per call, cannot carry
binary values on the console producer, and the Memcached image ships no client.

**Decision.** The worker drives Kafka with `github.com/twmb/franz-go` (pure Go, `kgo` and `kadm`):
producing with key and headers, creating topics, and reading log start/end and committed group offsets.
Its dialer maps every address to the broker container's unique name, so it dials nothing else. Avro
payloads use the single-object encoding from `github.com/linkedin/goavro/v2` with the schema from the
approved contract. Memcached is driven over its text protocol by a small client in `internal/lab` that
dials only the cache container. The broker runs the `apache/kafka` image as a single-node KRaft broker,
non-root, read-only rootfs with tmpfs configuration, log and data directories.

**Consequences.** Three new Go dependencies (franz-go with its compression libraries, goavro with
snappy), all pure Go, BSD/Apache licensed. Kafka depth no longer needs a JVM probe; readiness still
uses `kafka-broker-api-versions.sh` once per poll with a small heap. Other Kafka-compatible images and
other caches stay UNKNOWN until they get the same hardening and a driver.

**Alternatives.** Kafka CLI tools via exec (JVM per probe, no binary payloads); `segmentio/kafka-go`
(no admin offsets API of the same completeness); a schema registry container (more infrastructure, not
needed for single-object encoding); `bradfitz/gomemcache` (no key listing for pattern invalidation).
