# Checklist — 008 Real open-source scenarios

- [x] Every rule in spec.md has a test (tasks.md); the tests were written in the same PR as the scenarios,
      so a test-first order is not recorded.
- [x] Deny cases tested: a vendored file or derived statement that differs from upstream fails
      `TestOSSVendoredDigests` (and `fetch.sh`).
- [x] No verdict is weakened: supabase auth is `INCONCLUSIVE` (PL/pgSQL gap), miniflux has no passing order
      (`CODE_CHANGE_REQUIRED`), Atlas lint is `NOT_RUN`.
- [x] No execution path runs model-produced or bundle-supplied shell text; upstream code is never built or run.
- [x] Traceability (RL-NFR-06, RL-T-08, RL-T-23, RL-FR-06) and CHANGELOG are updated; no compatibility-matrix
      row is needed (no new runtime or engine).
- [x] Lab evidence recorded: benchmarks/oss/README.md "Lab results" (PR #16, without host or date) and the
      RolloutBench lab v1 run of 2026-12-22 with host, commit and per-case results
      (benchmarks/results/lab/rolloutbench-lab-v1.json, PR #26).
- [ ] Stage 0 interviews (owner).
