# Analyze — 017 Deterministic IR contract order

- Backfilled: this folder was written after PR #29 was merged, from its commit messages, diff and
  traceability; SD-03 asks for it before coding.
- IDs used: SD-03, RL-NFR-05, RL-FR-07, RL-FR-10, RL-FR-27; all exist in traceability.yaml.
- Coverage: scenarios 1 and 6 map to T-017-01 and T-017-04, 2–3 to T-017-02, 4 to T-017-03, 5 to
  T-017-04; the linearity edge case to T-017-05. Every done task names files and tests that exist.
- Consistency with the code: traceability RL-NFR-05 describes the root cause and the guards ("200
  repeated builds and shuffled-file-order copies of every RolloutBench lab case, a repeated
  campaign/replay of the reported case through the engine, and a seeded property test over the
  reference examples"); RL-FR-10 notes the conflict rule; both match the tests named in tasks.md.
- Conflicts: none; the conflict rule follows RL-FR-10 (unknowns are reported, never guessed).
- Gaps, stated plainly: the RolloutBench lab result still records replay 73/74 on the 0.1.1
  catalogue (`benchmarks/results/lab/rolloutbench-lab-v1.json`); no lab rerun after the fix is
  recorded (T-017-06). traceability has no gap line for RL-NFR-05 or RL-FR-10.
- Open assumptions: the mismatch was caused only by the map order fixed here; that is supported by
  the determinism tests, not yet by a lab rerun.
