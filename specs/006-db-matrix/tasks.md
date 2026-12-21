# Tasks

| # | Task | Tests |
|---|------|-------|
| T1 | Database engine and version from image | internal/inventory/migtools_test.go::TestDatabaseImage |
| T2 | Flyway versioned names | internal/inventory/migtools_test.go::TestFlywayVersion |
| T3 | Alembic static view and unknown shapes | internal/inventory/migtools_test.go::TestParseAlembicOps, internal/inventory/migtools_test.go::TestParseAlembicUnknownShapes |
| T4 | Inventory of flyway/alembic recipes; MySQL non-transactional | internal/inventory/migtools_test.go::TestInventoryMigrationTools |
| T5 | Recipe validation and runner pinning | internal/releases/migtools_test.go::TestMigrationToolRecipes |
| T6 | PostgreSQL 16/17 manifest, profile notes, MySQL container | internal/lab/dbmatrix_test.go::TestPostgresMatrixManifest, internal/lab/dbmatrix_test.go::TestDatabaseProfileNotes, internal/lab/dbmatrix_test.go::TestMySQLLabDatabase |
| T7 | Runner job contract, invocations, hardening, packing | internal/lab/dbmatrix_test.go::TestToolJobValidate, internal/lab/dbmatrix_test.go::TestToolInvocations, internal/lab/dbmatrix_test.go::TestRunnerContainerHardening, internal/lab/dbmatrix_test.go::TestTarFiles |
| T8 | MySQL client access, oracle account, snapshots | internal/labdb/mysql_test.go::TestMySQLReadOnlyOracle, internal/labdb/mysql_test.go::TestSingleStatement, internal/labdb/mysql_test.go::TestMySQLSnapshotArgv |
| T9 | Acked writes on MySQL | internal/oracle/mysql_test.go::TestAckedPresentMySQL |
| T10 | Rehearsal runner steps, reverse, MySQL paths, notes | internal/rehearsal/dbtools_test.go::TestToolJobFromRecipe, internal/rehearsal/dbtools_test.go::TestRunToolOutcomes, internal/rehearsal/dbtools_test.go::TestDownViewAlembic, internal/rehearsal/dbtools_test.go::TestMySQLSessionPaths, internal/rehearsal/dbtools_test.go::TestRuntimeDatabaseNotes |
| T11 | Docker lab: PostgreSQL matrix, MySQL, Flyway, Alembic (docker) | internal/lab/dbmatrix_docker_test.go::TestDockerPostgresMatrix, internal/lab/dbmatrix_docker_test.go::TestDockerMySQLLab, internal/lab/dbmatrix_docker_test.go::TestDockerFlywayRunner, internal/lab/dbmatrix_docker_test.go::TestDockerAlembicRunner |
| T12 | CI `lab-db-matrix`, `just test-lab-db`, Alembic runner image | ci.yml job `lab-db-matrix` |
| T13 | Docs and traceability | scripts/spec/check.py |
| T14 | MySQL backfill: key codecs, batch script, resume flow, real server, rehearsal wiring | internal/backfill/mysql_test.go::TestMySQLKeyCodec, internal/backfill/mysql_test.go::TestMySQLStatements, internal/backfill/mysql_test.go::TestRunMySQLFlow, internal/backfill/mysql_test.go::TestInterruptResumeMySQL, internal/rehearsal/dbtools_test.go::TestMySQLSessionPaths |
| T15 | Flyway file kinds, undo binding, repeatable runs, undo reverse with history cleanup | internal/releases/migtools_test.go::TestParseFlywayFile, internal/releases/migtools_test.go::TestFlywayUndoAndRepeatableRecipes, internal/inventory/migtools_test.go::TestInventoryMigrationTools, internal/lab/dbmatrix_test.go::TestFlywayForgetSQL, internal/lab/dbmatrix_test.go::TestToolInvocations, internal/rehearsal/dbtools_test.go::TestFlywayUndoReverse |
| T16 | Alembic merge, branch labels and depends_on (static view and runner job) | internal/inventory/migtools_test.go::TestParseAlembicGraphs, internal/inventory/migtools_test.go::TestParseAlembicUnknownShapes, internal/rehearsal/dbtools_test.go::TestToolJobFromRecipe |
| T17 | Kube lab runner pods and policies | internal/lab/kubemig_test.go::TestKubeRuntimeRunTool, internal/lab/kubemig_test.go::TestKubeRuntimeRunToolStartFailure |
| T18 | Docker and kind lab tests (docker, kind) | internal/lab/dbmatrix_docker_test.go::TestDockerMySQLBackfill, internal/lab/dbmatrix_docker_test.go::TestDockerFlywayRunner, internal/lab/dbmatrix_docker_test.go::TestDockerAlembicMergeRevision, internal/lab/kind_test.go::TestKindMigrationRunner |
| T19 | Atomic MySQL restore: statement sequence, failures leave the original, manifest, real server, Docker lab | internal/labdb/mysqlrestore_test.go::TestRestoreMySQLSequence, internal/labdb/mysqlrestore_test.go::TestRestoreMySQLFailuresLeaveOriginal, internal/labdb/mysqlrestore_test.go::TestMySQLManifestOf, internal/labdb/mysqlrestore_test.go::TestRestoreMySQLLocalServer, internal/labdb/mysql_test.go::TestMySQLSnapshotArgv, internal/rehearsal/dbtools_test.go::TestMySQLSessionPaths, internal/lab/dbmatrix_docker_test.go::TestDockerMySQLRestoreAtomic |
