# Tasks — 009 Reference-host benchmark series

| ID | Status | Task | Requirements | Files | Tests | PR |
|---|---|---|---|---|---|---|
| T-009-01 | done | Statistics helper: nearest-rank p95, median, cold samples, targets, report and Markdown | RL-NFR-02; RL-NFR-04 | scripts/bench/benchstats.py | scripts/bench/test_benchstats.py::test_nearest_rank_matches_planner_harness; scripts/bench/test_benchstats.py::test_cold_is_first_sample_of_each_process; scripts/bench/test_benchstats.py::test_target_uses_worst_of_cold_and_all; scripts/bench/test_benchstats.py::test_markdown_numbers_come_from_report | #20 |
| T-009-02 | done | Deny cases: undersized or truncated model, failed and too few lab setups | RL-NFR-02; RL-NFR-04 | scripts/bench/benchstats.py | scripts/bench/test_benchstats.py::test_truncated_or_too_small_model_never_meets_target; scripts/bench/test_benchstats.py::test_failed_setups_stay_in_the_denominator; scripts/bench/test_benchstats.py::test_fewer_than_twenty_setups_is_inconclusive; scripts/bench/test_benchstats.py::test_all_failed | #20 |
| T-009-03 | done | Planner harness writes raw per-call samples | RL-NFR-02 | crates/planner/tests/nfr02_bench.rs; benchmarks/results/nfr02-planner-p95.json | crates/planner/tests/nfr02_bench.rs::nfr02_planner_p95; crates/planner/tests/nfr02_bench.rs::nfr02_reference_model_size | #20 |
| T-009-04 | done | Lab containers pinned to the series CPU set | RL-NFR-04 | internal/lab/docker.go | internal/lab/cpuset_test.go::TestCPUSetPinsCreatedContainers; internal/lab/cpuset_test.go::TestNoCPUSetByDefault; internal/lab/cpuset_test.go::TestCPUSetRejectsMalformed | #20 |
| T-009-05 | done | Cached lab setup series, request to lab.ready | RL-NFR-04 | internal/rehearsal/labsetup_bench_test.go | internal/rehearsal/labsetup_bench_test.go::TestReferenceLabSetupSeries | #20 |
| T-009-06 | done | Reference-host runner, hardware probe and just recipe | RL-NFR-02; RL-NFR-04 | scripts/bench/reference-host.sh; scripts/bench/hw-probe.sh; justfile | scripts/bench/reference-host.sh | #20 |
| T-009-07 | done | Measured 8-CPU planner and lab series recorded with hardware | RL-NFR-02; RL-NFR-04 | benchmarks/results/reference-host.json; docs/benchmarks/reference-host.md; benchmarks/README.md | scripts/bench/test_benchstats.py::test_cli_report_round_trip | #20 |
| T-009-08 | open | Cold image pull and build timings measured separately | RL-NFR-04 | — | — | — |
| T-009-09 | open | Series repeated on a physical 8 vCPU / 32 GiB reference host | RL-NFR-02; RL-NFR-04 | — | — | — |
