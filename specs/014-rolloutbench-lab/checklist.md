# Checklist — 014 RolloutBench lab v1

- [x] Every rule in spec.md has a test written first (or the reason it could not be). Backfilled:
      test order is not recorded; every rule has a test in `internal/benchlab`.
- [x] Boundary and deny cases are tested: holdout ids in tuning paths, manifest drift, weak
      verdicts in the metrics, mixed lab modes.
- [x] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass
      (`TestMetricsFalseTestedPassAndNoWeakVerdictCountsAsPass`).
- [x] No execution path runs model-produced or bundle-supplied shell text.
- [x] Traceability, compatibility matrix and CHANGELOG are updated.
- [ ] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap:
      the lab runs are recorded with their host in `benchmarks/results/lab/rolloutbench-lab-v1.json`;
      that host is a developer workstation, not a dedicated reference machine, and no independent
      pilot or third-party run exists.
