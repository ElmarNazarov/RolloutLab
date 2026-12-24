# Decisions — 014 RolloutBench lab v1

- D1 (reversible): the catalogue is generated (22 change families on 13 bases, `internal/benchlab/catalog.go`)
  instead of hand-written cases, so every certified runtime, store and broker gets planned positive
  and negative cases (`TestCatalogBackendCoverage`).
- D2 (reversible): the holdout is selected per change family with a fixed seed (20261222) and
  published only as a SHA-256 commitment over ids and digests (`internal/benchlab/holdout.go`);
  membership is disclosed in the results summary after the run.
- D3 (reversible): a changed case, expectation or input digest is a new benchmark version; the
  harness refuses a manifest that does not match the catalogue.
- D4 (reversible): the model-on arm is recorded as `NOT_RUN` with its reason, never estimated.
- D5 (reversible): the static linter arm is squawk pinned by digest on PostgreSQL cases only.
- D6 (reversible): the harness state lives in the Docker volume `rl-bench-lab-state` so a resumed run
  can still replay earlier bundles.
- D7 (ADR 0002): lab campaigns run on the Docker engine lab with internal networks —
  docs/adr/0002-docker-engine-lab-with-internal-networks.md.
- No RFC applies: the benchmark follows technical specification §12 (private).
