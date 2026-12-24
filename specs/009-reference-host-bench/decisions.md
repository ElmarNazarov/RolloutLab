# Decisions — 009 Reference-host benchmark series

- D1 (reversible): the reference host is emulated by a container pinned to 8 CPUs
  (`--cpuset-cpus=0-7 --cpus=8`) on a bigger Docker host; memory is capped at the Docker VM maximum.
  Fewer resources than the reference make a passing result conservative, never optimistic.
- D2 (reversible): p95 uses the nearest-rank method of the planner harness
  (`crates/planner/tests/nfr02_bench.rs`) so the two harnesses agree; the target compares the worse
  of cold p95 and all-call p95.
- D3 (reversible): the cold sample is the first `plan()` call of each fresh process; 20 processes
  give 20 cold samples.
- D4 (reversible): lab setup is timed from the rehearsal `Env.open` request (lab up, baseline,
  fixture, old revision healthy) to `lab.ready`; images are cached beforehand.
- D5 (reversible): `DockerClient.SetCPUSet` pins lab containers and is set only by the series
  (`ROLLOUTLAB_LAB_CPUSET`); normal labs are never pinned.
- D6 (reversible): failed setups stay in the run count and fewer than 20 runs is INCONCLUSIVE, so a
  flaky lab cannot improve the median by dropping runs.
- D7: the lab runs through the existing Docker lab runtime
  ([ADR 0002](../../docs/adr/0002-docker-engine-lab-with-internal-networks.md)); the planner
  runs as its isolated Rust process
  ([ADR 0001](../../docs/adr/0001-planner-as-isolated-rust-process.md)).
- D0 (ADR 0010): this folder uses the local Spec Kit templates
  ([ADR 0010](../../docs/adr/0010-local-spec-kit-templates.md)) and was backfilled after delivery.
