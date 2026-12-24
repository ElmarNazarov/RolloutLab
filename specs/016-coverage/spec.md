# 016 Statement and branch coverage (RL-NFR-17)

Backfilled after delivery from PR #1 (with #19, #27 and #28); SD-03 asks for this folder before coding.

## Problem

RL-NFR-17 asks for 85% branch-aware coverage of the critical control, policy and planner logic.
Before PR #1 the Go statement floors were below the measured levels; campaign and rehearsal could
not be covered without the Docker lab; there was no branch-coverage measurement for Go, Rust,
Python or TypeScript.

## Requirements

- RL-NFR-17: Go statement-coverage floors for the critical packages, ratcheted to the CI-measured
  levels (raise, never lower), enforced in CI.
- RL-NFR-17: an in-memory lab runtime so campaign and rehearsal paths are covered without Docker.
- RL-NFR-17: pinned branch-coverage measurement for Go (gobco), Rust (cargo-llvm-cov --branch),
  Python (coverage.py --branch) and TypeScript (@vitest/coverage-v8) with ratcheted floors, every
  measured target at or above 85%.
- Bugs found by the new tests are fixed with a regression test (RL-NFR-01, RL-NFR-03, RL-FR-14,
  RL-FR-32, RL-NFR-09, RL-NFR-10).

## Acceptance scenarios

1. **Statement floors.** Given a package below its floor in `scripts/ci/coverage-thresholds.txt`,
   when `scripts/ci/coverage.sh` runs in CI, then the go job fails.
2. **Branch floors.** Given a target below its floor in `scripts/ci/branch-coverage-thresholds.txt`,
   when `scripts/ci/branch-coverage.sh` runs (rust, go, python, typescript jobs), then the job fails.
3. **In-memory lab.** Given `rehearsaltest.Runtime`, when campaign and rehearsal tests run without
   the Docker socket, then full campaigns, the recovery ladder and failure paths run with no
   container, shell or SQL text.
4. **Unparsable counts.** Given an oracle count that is NULL or non-numeric text, then the predicate
   is INCONCLUSIVE, not PASS (`TestToInt`).
5. **Policy defaults.** Given a policy with unset budget fields, then `policy.Effective` applies the
   documented defaults (maxTransitions 100) before clamping to the hard caps.
6. **Store faults.** Given a failing store or CAS call at any site of a lab campaign, then the
   campaign settles honestly without crashing the worker or leaving an unstored pass.
7. **Symlinked registry files.** Given a symlinked migration inside the registry, then the AI
   extraction refuses to follow it.

## Deny and edge cases

- Floors are only raised, never lowered; the measurement tools are pinned (gobco module hash,
  cargo-llvm-cov 0.9.4 on nightly-2026-12-15, coverage.py 7.18.0, @vitest/coverage-v8 4.1.12).
- Without `ROLLOUTLAB_PLANNER` the planner-backed campaign tests skip and campaign measures far
  lower; CI sets it.
- Docker lab tests are not part of the measurement.

## Non-goals

- Coverage of lab-only paths that run only in the Docker lab (Kafka client construction, gRPC
  health wait).
- Coverage targets for packages outside the critical list.
