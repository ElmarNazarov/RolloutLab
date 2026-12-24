# Analyze

- IDs used: RL-FR-02, RL-FR-04, RL-FR-11, RL-FR-13, RL-FR-14, RL-FR-20, RL-FR-22, RL-FR-23, RL-NFR-12,
  RL-NFR-16, RL-NFR-19, RL-FR-35, RL-T-03, SD-03, SD-05; all exist in the requirement index (specs/revision-manifest.json).
- Database and migration-tool requirements: RL-FR-11 (lab database container), RL-FR-13 (migration
  phase execution, runners), RL-FR-04 (change classifier for alembic/flyway), RL-FR-20 (oracle on MySQL),
  RL-NFR-16 (compatibility matrix). RL-FR-33 (plugin adapters, Liquibase) is unchanged.
- Every test named in tasks.md exists with that exact name and is declared in traceability.
- Conflict check: the inventory's "command adapters have no static view" rule now applies only to kinds
  without a built-in parser or plugin (Liquibase without its plugin, others). The compatibility matrix
  lists MySQL 8.4.6 and the Flyway and Alembic runners as lab-tested (their Docker tests passed) and
  PostgreSQL 16.10 as implemented; its Docker test passed.
- Assumptions confirmed by the passing Docker tests: the official `flyway/flyway:11.14.1` image
  runs as user 65534 with HOME on tmpfs and accepts `-baselineVersion=0` with
  `-ignoreMigrationPatterns=*:missing`; the MySQL entrypoint initialises on a read-only root
  filesystem with only `/var/lib/mysql`, `/var/run/mysqld` and `/tmp` writable; the pinned Python
  package versions of the reference Alembic runner resolve.
- The Docker lab test TestDockerMySQLRestoreAtomic and the kind test TestKindMigrationRunner (CI run
  50919961392) pass (traceability RL-FR-13). Remaining scope limit: restores of MySQL databases with
  views, routines, triggers or events are UNSUPPORTED.
- RL-FR-35 owns the kube lab; the runner pods (scenario 9) extend it for RL-FR-13 only.
