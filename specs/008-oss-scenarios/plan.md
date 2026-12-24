# Plan — 008 Real open-source scenarios

<!-- Written from what PR #16 and PR #26 delivered. -->

1. `internal/fixtures`: `uuid` generator (deterministic per seed), fixture-profile schema (RL-FR-06).
2. `benchmarks/oss/harness`: shared Go HTTP harness and Dockerfile; `build-images.sh` builds
   `rolloutlab-oss/<scenario>:old|new` from `app/<rev>` only.
3. `benchmarks/oss/<scenario>`: UPSTREAM, VENDORED, NOTICE, `_upstream/` (byte-identical copies), derived
   migrations and baseline, contracts, invariants, workload, policy, Compose topology, `release.yaml` with
   the upstream order as `pr-author`; `fetch.sh` verifies all of it against upstream.
4. Tests: `internal/campaign/oss_scenarios_test.go` (model level with the real planner, vendored digests,
   umami go/no-go campaign in the Docker lab) and `internal/rehearsal/oss_docker_test.go` (both orders of
   each scenario in the Docker lab).
5. Comparison: `benchmarks/oss/comparison/run.sh` (squawk, eugene, Atlas, pgroll pinned by digest), raw
   outputs in `benchmarks/results/oss-comparison/raw/`, classification in
   `benchmarks/results/oss-comparison.json`.
6. Docs: `benchmarks/oss/README.md`, `benchmarks/README.md`, CHANGELOG, traceability (RL-NFR-06, RL-T-08,
   RL-T-23, RL-FR-06).
7. PR #26: the scenarios as RolloutBench lab v1 bases (`internal/benchlab/catalog.go`), expected outcomes
   committed in `benchmarks/lab/manifest.json` before the run, results in `benchmarks/results/lab/`.

Failure model: a vendored file or derived statement that differs from upstream fails `fetch.sh` and
`TestOSSVendoredDigests`; uninterpretable SQL is a coverage gap (`INCONCLUSIVE`); a missing harness image
skips the Docker tests (never a pass); a tool that cannot run is `NOT_RUN`.
