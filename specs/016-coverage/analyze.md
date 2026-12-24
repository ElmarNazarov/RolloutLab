# Analyze — 016 Statement and branch coverage

- Backfilled: this folder was written after PRs #1, #19, #27 and #28 were merged, from their commit
  messages, diffs and traceability; SD-03 asks for it before coding.
- IDs used: SD-03, RL-NFR-17, RL-NFR-01, RL-NFR-03, RL-NFR-09, RL-NFR-10, RL-FR-14, RL-FR-32; all
  exist in traceability.yaml.
- Coverage: scenarios 1–2 map to T-016-01 and T-016-04, 3 to T-016-02, 4 to T-016-03, 5 to
  T-016-05, 6 to T-016-06, 7 to T-016-07. Every done task names files and tests that exist.
- Numbers as recorded (traceability RL-NFR-17): every measured branch target is at or above 85%;
  Go compiler 91.5, policy 99.0, campaign 88.4, oracle 97.4, rehearsal 98.2, domain 95.8,
  backfill 85.1; Rust 92.6; Python ai 100, sdk/python 100; TypeScript sdk 100, apps/web 93.5.
  Statement floors: compiler 98, policy 99, campaign 94, oracle 99, rehearsal 98, domain 95,
  backfill 91; Rust line coverage floor 85.
- Conflicts: none.
- Gaps, stated plainly:
  - From the RL-NFR-17 review: "Remaining uncovered branches are mostly unreachable guards
    (re-checks after earlier validation, encoder errors that cannot fail) and lab-only paths (Kafka
    client construction, gRPC health wait) exercised by the Docker lab tests, which branch coverage
    does not run. backfill sits at 85.1%, just above the target."
  - The branch numbers are a "local measurement 2026-12-22 in the CI configuration"
    (`scripts/ci/branch-coverage-thresholds.txt`), not taken from a recorded CI run; CI enforces the
    floors but the folder has no CI run id for them (T-016-10).
  - T-016-01 and T-016-04 have no unit test of their own; the CI jobs that run the scripts are the test.
- Open assumptions: gobco branch directions are an acceptable stand-in for "branch-aware" coverage
  of Go, which has no native branch coverage.
