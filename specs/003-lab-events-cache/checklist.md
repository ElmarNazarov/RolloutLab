# Checklist

- [ ] Every rule in spec.md has a failing-first test (tasks.md).
- [ ] Kafka runs non-root, read-only rootfs, no added capabilities, internal network only (TestKafkaContainerSpecReadOnlyNonRoot).
- [ ] An unreadable Kafka offset is -1, never 0 (TestKafkaDepthFromOffsets).
- [ ] Out-of-order never on a channel some contract does not allow (TestOutOfOrderOnlyWhereAllowed).
- [ ] Encoding failures, never-replayed corpora and seeds without a cache are UNSUPPORTED, never PASS.
- [ ] No assumed flag key; invalidation uses the contract key pattern.
- [ ] Docker tests (T11, T12) green, run once at the end.
- [ ] Traceability and compatibility updated; docs carry only requirement IDs.
