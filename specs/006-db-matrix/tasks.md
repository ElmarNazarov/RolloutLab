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
