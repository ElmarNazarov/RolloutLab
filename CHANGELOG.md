# Changelog

All notable changes are recorded here. The project follows semantic versioning from 1.0.

## [0.1.0-dev] - unreleased

First complete build against the Master specification 1.0-draft (2026-11-20).

### Added
- Rust transition IR, bounded planner with partial-order reduction, invariant checker, solver
  protocol (built-in finite engine, SMT-LIB export) and ddmin counterexample reducer.
- Go control plane: immutable releases with digest pinning, inventory and DDL classifier,
  IR compiler, Docker lab launcher with isolated networks and reaper, deterministic fixtures,
  typed workloads, oracle, resumable backfill, rehearsal with recovery ladder (rollback,
  reverse migrations, forward, restore with declared loss), durable campaigns with leases,
  signed Rollout Plan Bundles with offline replay.
- REST API (OpenAPI), CLI with documented exit codes, MCP server (stdio and Streamable HTTP),
  GitHub/GitLab webhooks, RehearsalRun operator, declarative plugin host.
- Web UI in English and Russian; Python and TypeScript SDKs; optional AI suggestion package.
- Container image, Compose profile, Helm chart, kind profile, CI workflows.
- RolloutBench v0 (model level): 0 false MODEL_PASS on 59 unsafe orders; baseline accepts 9.

### Verified
- Full warehouse campaign from the container image: planned order `TESTED_PASS` (two matching
  runs, rollback tested at step 2, forward at step 4); the pull-request order `OBSERVED_UNSAFE`
  after 3 steps; bundle replay reproduces the verdict.

### Known gaps
- See `docs/specifications/traceability.yaml` (`status: partial`).
