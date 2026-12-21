# Plan

1. `internal/inventory`: `DatabaseImage`/`Major`, `FlywayVersion`, `ParseAlembic` (literal `op.*`
   rendered as DDL); inventory reads flyway/alembic recipes; MySQL steps are non-transactional.
2. `internal/releases`: `RecipeDecl.Runner`, validation (file, runner, revision), runner pinned and
   bound to the recipe digest; `project.v1` schema `runner`.
3. `internal/lab`: database engine per topology image, MySQL container decl and probes, MySQL DSN
   rewrite, `DatabaseNotes`; `ToolJob`/`ToolRunner`, Flyway/Alembic argv and files, Docker
   `RunTool` on a private network, `Entrypoint` in the container spec, runner network cleanup in
   `Down`; `lab-manifest.v1` engine enum.
4. `internal/labdb`: `Conn` interface, `MySQLDB` over the client, SELECT-only oracle account,
   flags helpers, dump/restore argv.
5. `internal/oracle`: dialect-aware acked-write query.
6. `internal/rehearsal`: engine-aware session (connect, fixtures, steps, snapshots), runner steps
   and reverse, downgrade view for recovery, database and runtime notes; `internal/campaign`:
   `compose-mysql` lab runtime.
7. Docker lab tests, CI job `lab-db-matrix` (PostgreSQL 16/17), `just test-lab-db`, reference Alembic
   runner image, docs and traceability.

8. Gap closure: `backfill.RunMySQL` and `labdb.MySQLDB.Script`; `releases.ParseFlywayFile`, undo
   binding at load, repeatable runner argv, `lab.FlywayForgetSQL` after undo/reverse scripts;
   `inventory.ParseAlembic` graphs and `StartRevisions`; `KubeRuntime.RunTool` (kubemig.go);
   Docker and kind tests; `scripts/dev/kind-e2e.sh` loads the Flyway image.

Failure model: unsupported engine -> UNSUPPORTED; uncertified or contradictory profile -> UNKNOWN note;
tool exit != 0 -> step failure; runtime without runners or unsupported backfill key type -> UNSUPPORTED; invalid job ->
POLICY_DENIED/INVALID_INPUT before any container exists.
