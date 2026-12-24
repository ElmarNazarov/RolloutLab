# 008 Real open-source scenarios (RL-NFR-06, RL-T-08, RL-T-23, RL-FR-06)

Stage 0 of the technical specification (§1, §15, private) asks for at least three reproducible scenarios from real
open-source projects with licenses, a comparison with the nearest analogs on the same workloads, and a
go/no-go case where the final state passes, the transition breaks and an alternative order really
passes. This feature adds them under `benchmarks/oss/`.

## Scenarios

1. **Pinned upstream.** Each scenario records repository, license and the old/new commits; `fetch.sh`
   fetches them with git only, re-hashes the commit objects and checks every vendored file (byte for
   byte) and every derived statement against upstream.
2. **Rehearsable project.** Each scenario is a RolloutLab project whose old/new images serve the
   upstream data-access statements of the two revisions (`harness/`), with the upstream migration
   (split only at statement boundaries), contracts, invariants, workload and the upstream rollout order
   as the supplied candidate `pr-author`.
3. **Model.** The upstream order is `MODEL_UNSAFE` in every scenario; the planner returns a passing order
   only where one exists (umami) and `CODE_CHANGE_REQUIRED` otherwise; uninterpretable SQL (PL/pgSQL)
   is a coverage gap and the campaign is `INCONCLUSIVE`.
4. **Lab (go/no-go).** umami: the upstream order is `OBSERVED_UNSAFE`, the planner order `TESTED_PASS`.
   miniflux and supabase auth: migrate-first and roll-first both fail.
5. **Comparison.** squawk, eugene, Atlas and pgroll from pinned official images on the same change files;
   raw outputs and a classification are committed.
6. **Fixtures.** UUID primary keys without a database default need the `uuid` fixture generator
   (deterministic per seed, RL-FR-06).

## Deny and edge cases

- A vendored file or derived statement that differs from upstream fails `fetch.sh` and
  `TestOSSVendoredDigests`.
- Upstream code is never built or run; only git touches the fetched trees.
- A tool that cannot run (Atlas lint needs an account) is recorded as `NOT_RUN`, never as a result.

## Non-goals

- Running the full upstream applications; interviews with engineers (not possible here, no data
  fabricated); an independent benchmark (three scenarios chosen by the authors).
