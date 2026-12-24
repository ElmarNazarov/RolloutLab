# Analyze

- IDs used: RL-FR-16, RL-FR-17, RL-T-15, RL-T-16, RL-FR-11, RL-FR-18, RL-NFR-12, SD-05; all exist in
  the requirement index (specs/revision-manifest.json) and traceability.yaml.
- Every test named in tasks.md must exist with that exact name and be declared in traceability.
- Conflict check: RL-FR-11 requires read-only rootfs and no egress for infrastructure; Kafka meets it with
  tmpfs config/log/data dirs (D1). SD-05 (lab clients dial only lab hosts) holds for the Kafka dialer and
  the Memcached client, which dial only the engine's container.
- RL-FR-18 determinism: publish delivery order is now the plan order (sequential lane), reordering is a
  pure function of the plan.
- Open assumptions: the `apache/kafka` entrypoint keeps rendering into `/opt/kafka/config`; memcached
  supports `lru_crawler metadump`; consumers commit Kafka offsets to a group (consumers that do not
  commit are counted as never consuming: their events stay pending, INCONCLUSIVE/FAIL, never PASS).
- Results: every unit and Docker test named in tasks.md passed against real apache/kafka 3.9.0,
  RabbitMQ, Redis and Memcached engines. RL-FR-16, RL-FR-17 and RL-T-16 are implemented. RL-T-15 was left
  partial here (no Docker rehearsal ran a consuming service); it became implemented when the reference apps
  added old and new consumers on real engines (005-reference-apps: TestDockerGoReferenceRehearsal, PR #5;
  the Go Kafka worker, PR #15).
- Scope, not gaps: Avro nested records, arrays and maps (UNSUPPORTED), schema registries, RabbitMQ headers
  exchanges and non-apache/kafka brokers (UNKNOWN), cache engines other than Redis and Memcached (UNKNOWN).
- Found by the Docker runs and fixed: tmpfs ownership for the non-root broker, native compression libraries
  on a noexec tmpfs, and the group coordinator being unavailable on a fresh broker (depth read retried).
