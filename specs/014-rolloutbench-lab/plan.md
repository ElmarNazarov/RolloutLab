# Plan — 014 RolloutBench lab v1

1. `internal/benchlab`: catalogue and materialisation (`catalog.go`, `materialize.go`), holdout and
   commitment (`holdout.go`), manifest (`manifest.go`), resumable runner with replay and the squawk
   arm (`runner.go`, `squawk.go`), metrics (`metrics.go`), engine adapter (`engine.go`), host facts
   (`host.go`).
2. `benchmarks/lab/apps/warehouse-go-mysql`: a MySQL 8 reference project; `internal/inventory`:
   MySQL AUTO_INCREMENT keys count as database-generated (RL-FR-13).
3. `cmd/rolloutbench-lab`, `scripts/bench/lab.sh`, `just bench-lab`; `benchmarks/lab/manifest.json`
   written before any run.
4. Tests: catalogue, holdout, manifest, metrics, runner, squawk parsing and model-level design tests
   (`internal/benchlab/*_test.go`); Docker smoke `TestDockerBenchLabSmoke`.
5. Lab run on the reference projects; results in `benchmarks/results/lab/` (summary, cases, sql,
   squawk); rerun on the 0.1.1 catalogue in PR #25.
6. Docs: `benchmarks/lab/README.md`, `benchmarks/README.md`, CHANGELOG, traceability.

Failure model: manifest drift -> harness refuses to start; holdout id in a tuning path -> error;
campaign failure or timeout -> retried on resume, never counted as a pass; replay mismatch -> counted
against the replay rate; NOT_RUN arms -> recorded with a reason.
