# Decisions

- D1: Kafka runs only from the `apache/kafka` images: their entrypoint renders configuration from
  `KAFKA_*` variables into `/opt/kafka/config`, which becomes a tmpfs, so the root filesystem stays
  read-only. The broker starts as uid 1000 without capabilities, so its tmpfs mounts are created owned
  by 1000:1000 (tmpfs `uid`/`gid` options); the entrypoint copies its default configuration from
  `/etc/kafka/docker` into the empty config tmpfs. Docker tmpfs mounts are noexec, so the broker's
  snappy/zstd codecs could not load the native libraries they extract (a produce failed with
  UNKNOWN_SERVER_ERROR): one 32 MiB tmpfs `/opt/kafka/native` is exec (nosuid, nodev, owned by the
  broker user) and `KAFKA_OPTS` points both codecs at it; every other mount stays noexec. The lab's
  own producer sends uncompressed batches. Other Kafka-compatible images need different hardening and stay UNKNOWN.
- D2: the worker talks to Kafka with franz-go (pure Go) instead of the CLI tools inside the broker: exact
  offsets per partition without a JVM per probe, binary-safe values and headers. The dialer maps every
  advertised address to the broker container's unique name (aliases are ambiguous across parallel labs).
- D3: channel depth on Kafka is the largest consumer-group lag (each group must consume every event); with
  no group every retained event counts, mirroring a durable queue without consumers (RL-FR-16).
- D4: out-of-order delivery is shaped like duplicate delivery: automatic, deterministic (adjacent pairs
  swapped per window and channel) and only where every contract of the channel allows it; no workload
  fault kind is needed. Publish events are delivered sequentially in plan order.
- D5: Avro events use the single-object encoding (spec 1.10+), which needs no registry; libraries:
  `github.com/linkedin/goavro/v2`. Workload values are strings; they are coerced to the field type
  (int/long/float/double/boolean/string/bytes/enum, nullable unions); anything else is UNSUPPORTED.
- D6: the corpus is replayed when the first new reader version is active (the consumers under test), once.
  Corpus entries carry no ledger acks: their check is that the channel settles (`queueLag`, drain).
- D7: seed entries come from old-version cache contracts and are written before the old revision starts.
  New-version seeds are not written (new shapes are what new replicas write).
- D8: no default flag key: a lab with flags but no `flags` cache contract mirrors flags to the flags
  table only and records that the cache was not used for flags.
- D9: memcached is driven over TCP from the worker (the image ships no client); keys are listed with
  `lru_crawler metadump all` (memcached >= 1.4.31).
