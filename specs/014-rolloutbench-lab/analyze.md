# Analyze — 014 RolloutBench lab v1

- Backfilled: this folder was written after PR #26 (and the rerun in PR #25) was merged, from their
  commit messages, diffs, `benchmarks/lab/README.md` and traceability; SD-03 asks for it before coding.
- IDs used: SD-03, RL-NFR-05, RL-NFR-06, RL-T-08, RL-T-23, RL-FR-13; all exist in traceability.yaml.
- Coverage: scenario 1 maps to T-014-02/03, 2 to T-014-03, 3 to T-014-02, 4 to T-014-04, 5 to
  T-014-05, 6 to T-014-06, 7 to T-014-07. Every done task names files and tests that exist.
- Results as recorded (traceability RL-NFR-06, run 2026-12-22 on the 0.1.1 catalogue,
  `benchmarks/results/lab/rolloutbench-lab-v1.json`): 74/74 campaigns as expected; false
  `TESTED_PASS` 0; holdout alternatives found and lab-confirmed 9/9 (target 0.70); replay identical
  73/74 (target 0.95; 74/74 on the earlier 0.1.0 catalogue); the one mismatch was the IR
  nondeterminism fixed in PR #29 (folder 017). The technical specification's ">= 60 campaigns" is met by count (74).
- Not independent, stated plainly:
  - "The families and bases were chosen by the RolloutLab authors; this is not an independent
    benchmark." (`benchmarks/lab/README.md`).
  - No independent pilot and no third-party reproduction exists (T-014-11 open).
  - The run host recorded in the summary is a workstation (Intel Core Ultra 7 265KF, 20 logical
    CPUs, Docker Desktop on WSL2), the same machine as the reference-host series, whose own report
    says "Not the reference host"; there is no dedicated reference machine for the lab (T-014-10 open).
  - The holdout is protected by procedure (commitment, refusal in tuning paths) inside the same
    team; nobody outside the project held it.
- Other gaps (from `benchmarks/lab/README.md` and traceability): "Event and cache breaks remain
  contract-level only (model-detected, not lab-observable)"; gRPC/OpenAPI field changes are not in
  v1; the model-on arm is NOT_RUN (no model configured).
- Conflicts: none with the constitution (private); NOT_RUN and weak verdicts are never counted as a pass.
- Open assumptions: the holdout commitment in `benchmarks/lab/README.md` (sha256:cf9b8db7…) differs
  from the one in `benchmarks/lab/manifest.json` and the results summary (sha256:56b69dac…), which
  belong to the 0.1.1 catalogue (input digests changed with the example dependency upgrades, PR #25);
  the README value appears to be the 0.1.0 commitment and is stale.
