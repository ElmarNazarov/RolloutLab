# Checklist — 009 Reference-host benchmark series

- [x] Every rule in spec.md has a test written first (or the reason it could not be): statistics and
      report rules in `scripts/bench/test_benchstats.py` (the PR says tests first); CPU pinning in
      `internal/lab/cpuset_test.go`. The timing runs themselves are measurements, not unit tests.
- [x] Boundary and deny cases are tested: fewer than 20 setups, failed setups, all failed, truncated
      or undersized model, inconsistent processes, slow median.
- [x] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass.
- [x] No execution path runs model-produced or bundle-supplied shell text.
- [x] Traceability, compatibility matrix and CHANGELOG are updated (traceability and CHANGELOG; the
      compatibility matrix is not affected).
- [ ] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap:
      both series ran on one Docker Desktop (WSL2) host and are recorded with its hardware; the
      physical reference host and the cold pull/build timings are listed as gaps in analyze.md.
