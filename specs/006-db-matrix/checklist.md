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
- [ ] Docker lab test TestDockerPostgresMatrix green on postgres:16.10 and 17.6 - its version assertion
      read pgx int32 values as -1; fixed (TestOracleCountAndImageMajor); the Docker re-run passed.
- [ ] CI `lab-db-matrix` job green on both PostgreSQL images.
- [x] Traceability: RL-FR-11, RL-FR-13 and RL-FR-20 partial with gaps until the Docker tests are green.
