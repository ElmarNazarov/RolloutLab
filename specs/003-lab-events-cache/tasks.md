# Tasks

| # | Task | Tests |
|---|------|-------|
| T1 | Contract schema and registry validation (Avro schema, corpus, cache key pattern, seeds) | internal/releases/channels_contract_test.go::TestEventContractEncodingAndTopologySchema, internal/releases/channels_contract_test.go::TestCacheContractKeyPatternAndSeedSchema, internal/releases/channels_contract_test.go::TestCorpusAndAvroValidatedOnLoad |
| T2 | Inventory carries channel topology | internal/inventory/channels_test.go::TestChannelUseCarriesContractTopology |
| T3 | Avro/JSON codec | internal/workload/codec_test.go::TestAvroSingleObjectEncoding, internal/workload/codec_test.go::TestAvroCoercionErrors, internal/workload/codec_test.go::TestJSONEncodingDefault |
| T4 | Ordered publish lane, encoding in the runner | internal/workload/order_test.go::TestPublishesDeliveredInPlanOrder, internal/workload/order_test.go::TestRunnerEncodesPerClass |
| T5 | Kafka engine: manifest, hardening, readiness, offsets, dialer | internal/lab/kafka_test.go::TestBuildKafkaKRaftHardened, internal/lab/kafka_test.go::TestKafkaContainerSpecReadOnlyNonRoot, internal/lab/kafka_test.go::TestKafkaDepthFromOffsets, internal/lab/kafka_test.go::TestKafkaDialerPinsBroker |
| T6 | RabbitMQ exchanges and bindings | internal/lab/exchange_test.go::TestRabbitTopicAndFanoutBindings, internal/lab/exchange_test.go::TestRabbitDepthSumsBoundQueues |
| T7 | Memcached engine and key patterns | internal/lab/memcached_test.go::TestMemcachedSetGetInvalidate, internal/lab/memcached_test.go::TestBuildMemcachedEngine, internal/lab/memcached_test.go::TestKeyPatternGlobs |
| T8 | Rehearsal: reorder, corpus, seeds, flags, invalidation, profile note | internal/rehearsal/events_test.go::TestOutOfOrderOnlyWhereAllowed, internal/rehearsal/events_test.go::TestCorpusReplayedToNewConsumers, internal/rehearsal/events_test.go::TestCorpusNeverReplayedIsUnsupported, internal/rehearsal/events_test.go::TestCacheSeedFromOldContracts, internal/rehearsal/events_test.go::TestFlagKeyFromContract, internal/rehearsal/events_test.go::TestInvalidateUsesContractKeyPattern, internal/rehearsal/events_test.go::TestKafkaProfileWithoutBrokerIsUnknown |
| T9 | Oracle per-partition evidence | internal/oracle/partitions_test.go::TestQueueLagReportsPartitions |
| T10 | compose-pg-kafka lab runtime | internal/campaign/runtime_test.go::TestKafkaProfileIsLabRuntime |
| T11 | Docker: Kafka, exchanges, Memcached on real engines | internal/lab/events_docker_test.go::TestDockerKafkaBrokerLag, internal/lab/events_docker_test.go::TestDockerRabbitExchanges, internal/lab/events_docker_test.go::TestDockerMemcachedCache |
| T12 | Docker: rehearsal with Kafka, Avro, corpus, out-of-order and Memcached seeds | internal/rehearsal/events_docker_test.go::TestDockerRehearsalKafkaAvroCorpus |
| T13 | ADR 0008, compatibility, traceability | scripts/spec/check.py |
