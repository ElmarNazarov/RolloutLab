# Checklist

- [x] Every rule in spec.md has a failing-first test (tasks.md).
- [x] Kafka runs non-root, read-only rootfs, no added capabilities, internal network only (TestKafkaContainerSpecReadOnlyNonRoot).
- [x] An unreadable Kafka offset is -1, never 0 (TestKafkaDepthFromOffsets, TestKafkaTopicOffsetsAndErrors, TestKafkaDepthsRetryThenReportUnreadable).
- [x] Out-of-order never on a channel some contract does not allow (TestOutOfOrderOnlyWhereAllowed).
- [x] Encoding failures, never-replayed corpora and seeds without a cache are UNSUPPORTED, never PASS.
- [x] No assumed flag key; invalidation uses the contract key pattern.
- [x] Docker tests (T-003-11, T-003-12) green: TestDockerKafkaBrokerLag, TestDockerRabbitExchanges, TestDockerMemcachedCache, TestDockerBrokerCacheAndNetworkFaults, TestDockerRehearsalKafkaAvroCorpus, TestDockerRehearsalEventsCacheAndFaults.
- [x] Traceability and compatibility updated; docs carry only requirement IDs.
