# Analyze — 008 Real open-source scenarios

<!-- decisions.md, plan.md, checklist.md and this file were written after delivery (PR #16, PR #26); spec.md
     and the first tasks were written with PR #16. -->

- IDs used: RL-NFR-06, RL-T-08, RL-T-23, RL-FR-06, SD-01; all exist in the requirement index (specs/revision-manifest.json) and traceability.yaml.
- Coverage: spec scenarios 1-2 map to T-008-02, 3 to T-008-03, 4 to T-008-04 and T-008-06, 5 to T-008-05,
  6 to T-008-01; every done task names files and tests that exist.
- Results: TestDockerOSSUmamiGoNoGo records the go/no-go (upstream umami order `OBSERVED_UNSAFE`, planner
  order `TESTED_PASS`); miniflux and supabase auth fail in both orders. RolloutBench lab v1 (2026-12-22,
  Docker lab) confirms it: alt-oss-not-null-backfill/oss-umami `TESTED_PASS` with the PR-author order
  `OBSERVED_UNSAFE`; unsafe-oss-token-hash/oss-miniflux `MODEL_UNSAFE` and unsafe-oss-pk-swap/oss-supabase
  `INCONCLUSIVE`, both with the PR-author order `OBSERVED_UNSAFE`; all as expected.
- Conflicts: benchmarks/oss/README.md "Status and gaps" still says the lab results are not recorded, while its
  "Lab results" section records them; the README is outside this folder and is left for a docs change.
- Gaps: three scenarios chosen by the authors (no independent benchmark); the harness serves upstream
  statements, not the whole applications; PL/pgSQL is not interpreted; Atlas lint not compared; the Docker
  tests skip when the harness images are missing, so a run without `build-images.sh` proves nothing; the
  Stage 0 interviews are not done (owner, T-008-08).
- Open assumptions: the ORM-derived statements of umami and supabase auth match what Prisma and pop issue at
  the pinned commits (derived from the upstream model and call site, not observed from a running upstream application).
