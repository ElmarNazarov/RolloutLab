# Plan — 016 Statement and branch coverage

1. `scripts/ci/coverage-thresholds.txt`, `scripts/ci/coverage.sh`: Go statement floors at the CI
   levels (PR #1), raised after each test round (PRs #19, #27, #28).
2. `internal/rehearsal/rehearsaltest/fakelab.go`, `internal/rehearsal/dbtools.go`: in-memory lab;
   tests in `internal/rehearsal/fakelab_test.go`, `internal/campaign/fakelab_test.go`,
   `internal/campaign/retention_faults_test.go` (PR #19).
3. Compiler, oracle and backfill edge tests; `internal/oracle/oracle.go` toInt fix (PR #27).
4. `scripts/ci/branch-coverage.sh`, `scripts/ci/branch-coverage-thresholds.txt`, `just coverage-branch`,
   CI rust, go, python and typescript jobs (PR #27).
5. Branch test round: Rust crates, policy, campaign, rehearsal, ai, SDKs and web; fixes in
   `internal/policy/policy.go`, `internal/campaign/pipeline.go`, `ai/src/rolloutlab_ai/extraction.py` (PR #28).
6. Traceability RL-NFR-17 with the measured numbers.

Failure model: coverage below a floor fails the CI job; a store fault fails the campaign honestly
instead of crashing; an unparsable count is INCONCLUSIVE.
