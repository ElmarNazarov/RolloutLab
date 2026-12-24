# 014 RolloutBench lab v1 (RL-NFR-05, RL-NFR-06, RL-T-08, RL-T-23)

Backfilled after delivery from PR #26; SD-03 asks for this folder before coding.

## Problem

RolloutBench v0 and the known-negative suite measured the planner at model level and with faked lab
outcomes; lab-level evidence came from a few curated rehearsals. Technical specification §12 (private) asks for a lab-level
benchmark with expected outcomes recorded before any run, a holdout, comparisons against other
approaches, and lab-level replay (RL-NFR-05), zero false `TESTED_PASS` (RL-NFR-06), detection of
unsafe intermediate states (RL-T-08) and selection of a valid alternative order (RL-T-23).

## Requirements

- RL-NFR-06: a generated catalogue of lab campaigns (unsafe, alternative, control) over every
  certified lab runtime, store and broker; false `TESTED_PASS` counted by the harness, target 0.
- RL-NFR-05: every completed campaign is replayed from its signed bundle; the replay rate is
  measured against the 95% target.
- RL-T-08: PR-author orders with a valid final state and unsafe transitions are detected
  (`MODEL_UNSAFE` or `OBSERVED_UNSAFE`).
- RL-T-23: the share of holdout alternatives found and lab-confirmed is measured against the 70%
  target.

## Acceptance scenarios

1. **Expectations before the run.** Given the catalogue, when `benchmarks/lab/manifest.json` is
   written, then every development case has its PR-author order, expected outcome, definition digest
   and input digest, and the holdout appears only as a SHA-256 commitment with its seed and size.
2. **Manifest drift.** Given a changed case, expectation or input, when the harness starts, then it
   refuses to run (`TestManifestMatchesCommitted`): a change is a new benchmark version.
3. **Holdout protection.** Given a tuning path (`-mode dev`, the model-level design test), when it
   asks for a holdout id, then it is refused, never silently filtered (`TestTuningRefusesHoldout`).
4. **Model-level design check.** Given the development cases and the real planner, then no unsafe or
   alternative PR-author order is `MODEL_PASS`, no unsafe case gets a passing planner order, every
   alternative has one and every control's PR order is `MODEL_PASS` (`TestDevCasesModelLevel`).
5. **Lab run and resume.** Given `just bench-lab`, when it is interrupted and run again, then
   finished cases are skipped and per-case results are kept (`TestRunnerResumesAndWritesPerCaseResults`).
6. **Metrics.** Given per-case results, then the harness computes false `TESTED_PASS`, holdout
   alternative share, replay rate, PR-author detection, backend coverage and timings; UNKNOWN,
   INCONCLUSIVE, NO_TESTED_PLAN, NOT_RUN and errors never count as a pass.
7. **Comparison arms.** Given the same cases, then the PR-author arm, the squawk arm (pinned digest,
   PostgreSQL only) and the model-on arm are recorded; with no model provider the model-on arm is
   `NOT_RUN` with its reason and a zero AI budget, never a result.

## Deny and edge cases

- A holdout case asked for by a tuning path is an error.
- A manifest that does not match the catalogue stops the harness before any campaign.
- Cases that did not run stay in the holdout denominator.
- MySQL cases are `NOT_RUN` in the squawk arm; event, cache and v2 DB-contract breaks are marked
  `labObservable: false` (model-detected only).
- An alternative whose lab-confirmed order equals the unsafe PR order counts as a false `TESTED_PASS`.

## Non-goals

- An independent benchmark: the families and bases were chosen by the RolloutLab authors.
- Independent pilots or third-party reproduction.
- gRPC/OpenAPI field changes and lab-observable consumer-before-producer cases (not in v1).
- A model-on comparison (no model-suggestion path in the engine).
