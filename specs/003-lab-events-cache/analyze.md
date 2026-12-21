# Analyze

- IDs used: RL-FR-16, RL-FR-17, RL-T-15, RL-T-16, RL-FR-11, RL-FR-18, RL-NFR-12, SD-05; all exist in
  requirements.yaml and traceability.yaml.
- Every test named in tasks.md must exist with that exact name and be declared in traceability.
- Conflict check: RL-FR-11 requires read-only rootfs and no egress for infrastructure; Kafka meets it with
  tmpfs config/log/data dirs (D1). SD-05 (lab clients dial only lab hosts) holds for the Kafka dialer and
  the Memcached client, which dial only the engine's container.
- RL-FR-18 determinism: publish delivery order is now the plan order (sequential lane), reordering is a
  pure function of the plan.
- Open assumptions: the `apache/kafka` entrypoint keeps rendering into `/opt/kafka/config`; memcached
  supports `lru_crawler metadump`; consumers commit Kafka offsets to a group (consumers that do not
  commit are counted as never consuming: their events stay pending, INCONCLUSIVE/FAIL, never PASS).
