# Checklist

- [x] Tests first for the oracle (TestAckedPresentMySQL failed before the dialect branch) and the static
      parsers; launcher contracts tested before any container exists.
- [x] Never weaker verdicts: uncertified/contradictory profiles are UNKNOWN notes, MySQL backfill and
      runtimes without runners are UNSUPPORTED, tool failures are step failures.
- [x] No shell text from a bundle or model: runner argv, `alembic.ini` and `env.py` are generated; the
      bundle contributes only the approved migration file; job argv must start with the tool.
- [x] Runner isolation: pinned image, user 65534, read-only rootfs, no capabilities, private network with
      the lab database only, cleanup after the job and in `Down`.
- [x] Lab-only: every target is the local lab database; no new endpoints, no published ports.
- [x] Unit tests, gofmt and go vet pass for the touched packages.
- [x] Docker lab tests TestDockerMySQLLab, TestDockerFlywayRunner and TestDockerAlembicRunner green.
- [x] Docker lab test TestDockerPostgresMatrix green on postgres:16.10 and 17.6 - its version assertion
      read pgx int32 values as -1; fixed (TestOracleCountAndImageMajor); the Docker re-run passed.
- [x] CI `lab-db-matrix` job green on both PostgreSQL images (CI run 51153587284 on main, commit 0ba2d12).
- [x] Traceability: RL-FR-11, RL-FR-13 and RL-FR-20 were partial with gaps until the Docker tests were green;
      they are implemented.
- [x] Tests first for the MySQL backfill flow, the Flyway undo reverse step, Alembic graphs and the
      kube runner (each failed to build before its implementation).
- [x] MySQL backfill checked against a MySQL 8.4.6 server (TestInterruptResumeMySQL run inside the
      server container): interrupt and resume, fallback, re-run, character and binary keys.
- [x] Flyway repeatable runs, multi-head Alembic stamp/upgrade/downgrade and the history cleanup SQL
      checked by hand against flyway/flyway:11.14.1, the reference Alembic runner, PostgreSQL 17.6
      and MySQL 8.4.6.
- [x] Never weaker verdicts: unsupported backfill key types and runtimes without runners are
      UNSUPPORTED; a runner pod that cannot start is an infrastructure error.
- [x] No shell text from a bundle or model in the kube runner: fixed argv through pods/exec.
- [x] Docker lab tests TestDockerMySQLBackfill, TestDockerFlywayRunner (repeatable and undo),
      TestDockerAlembicRunner, TestDockerAlembicMergeRevision, TestDockerMySQLLab and
      TestDockerPostgresMatrix green.
- [x] Atomic MySQL restore checked against a MySQL 8.4.6 server (TestRestoreMySQLLocalServer run inside
      the server container): truncated dump, failing statement and manifest mismatch leave the
      database unchanged; a good restore swaps all tables; a view is refused as UNSUPPORTED.
- [x] Docker lab test TestDockerMySQLRestoreAtomic green (traceability RL-FR-13).
- [x] Kind test TestKindMigrationRunner green (scripts/dev/kind-e2e.sh, CI run 50919961392).
