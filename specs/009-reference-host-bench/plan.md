# Plan — 009 Reference-host benchmark series

1. `crates/planner/tests/nfr02_bench.rs`: optional raw per-call samples
   (`ROLLOUTLAB_NFR02_SAMPLES`) for the series; `benchmarks/results/nfr02-planner-p95.json`
   regenerated.
2. `internal/lab/docker.go`: `DockerClient.SetCPUSet`; tests in `internal/lab/cpuset_test.go`.
3. `internal/rehearsal/labsetup_bench_test.go`: `TestReferenceLabSetupSeries`, 20 cached warehouse
   setups from request to `lab.ready`.
4. `scripts/bench/benchstats.py` (tests first in `scripts/bench/test_benchstats.py`): nearest-rank
   p95, median, hardware parsing, report build and Markdown rendering.
5. `scripts/bench/reference-host.sh` and `scripts/bench/hw-probe.sh`: pinned containers, hardware
   probe, `just bench-reference-host`.
6. Results and docs: `benchmarks/results/reference-host.json`, `docs/benchmarks/reference-host.md`,
   `benchmarks/README.md`, CHANGELOG, traceability.

Failure model: a truncated or undersized model, inconsistent processes or missing planner files are
errors; fewer than 20 lab setups is INCONCLUSIVE; failed setups count against the median; a slow
median or p95 fails the target; none of these is reported as "meets target".
