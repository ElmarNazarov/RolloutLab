# Analyze — 011 Team profile operations

This folder was backfilled after delivery from PR #22 (1962b49) and PR #33 (0ba2d12); it was not
written before coding as SD-03 asks.

- IDs used: RL-NFR-11, RL-NFR-20, RL-T-30, SD-03; all exist in the requirement index (specs/revision-manifest.json) and traceability.yaml.
- Coverage: scenarios 1 and 2 map to T-011-01 and T-011-03; scenario 3 to T-011-02; scenario 4 to
  T-011-04; scenario 5 to T-011-05; scenario 6 to T-011-06 and T-011-07; scenario 7 to T-011-08 and
  T-011-09. Every done task names files and tests that exist.
- Recorded numbers (`docs/benchmarks/pitr-drill.md`, single Docker host, PostgreSQL 17.6,
  `archive_timeout=60`): end-of-archive restore RTO 3.9 s, crash RPO 51.7 s; restore to T1 RTO 14.0 s
  including control-plane verification, RPO at the target 0.6 s. Earlier restore drill RTO 11 s
  (traceability). TestS3CASMinIO and TestArchiveMinIO passed against the pinned MinIO;
  TestMigrationDigestsPG passed against PostgreSQL 17.6 (traceability).
- Conflicts: the RL-NFR-20 gap text in traceability.yaml still names the "published v0.1.0
  release", while `docs/guides/install.md` uses 0.1.1 since PR #33.
- Gaps (from traceability.yaml):
  - "The install-from-docs CI job (published v0.1.0 release on a fresh GitHub-hosted runner) has been
    added but no run result has been recorded yet." (RL-NFR-20; T-011-11)
  - "No installation by an independent third party has been observed; install-from-docs is
    clean-host evidence only." (RL-NFR-20; T-011-13)
  - "The team Compose overlay (compose.team.yaml) has been validated by its components (MinIO tests,
    PITR drill) but not started end to end with docker compose." (RL-NFR-20; T-011-12)
  - "Independent setup by a third party has not happened." and "No install-from-docs run result has
    been recorded yet." (RL-T-30)
  - RL-NFR-11 notes: the drills must be re-run on production-sized data (T-011-14).
- Open assumptions: crash RPO is bounded by `archive_timeout` plus the upload of the last segment;
  restore time grows with data size and WAL since the last base backup (not measured beyond the
  reference data size). RL-NFR-20 and RL-T-30 stay partial.
