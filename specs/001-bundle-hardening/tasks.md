# Tasks

| # | Task | Tests |
|---|------|-------|
| T1 | `SourceLimits` (file, tree, release) and validation | internal/releases/registry_limits_test.go::TestSourceLimitsValidation |
| T2 | ReadTree analyses up to the cap, oversized above; exact tree boundary; drift above the cap | internal/releases/registry_limits_test.go::TestReadTreeCapBoundary, internal/releases/registry_limits_test.go::TestReadTreeDefaultCap, internal/releases/registry_limits_test.go::TestReadTreeTreeLimitBoundary, internal/releases/registry_limits_test.go::TestOversizedFileChangeChangesDigest |
| T2b | Release-wide analysed byte budget | internal/releases/registry_limits_test.go::TestReleaseSourceBudget |
| T3 | Inventory analyses a large file and reports one above the cap | internal/inventory/inventory_test.go::TestLargeSourceFileAnalysed, internal/inventory/inventory_test.go::TestOversizedSourceFileReportedAsUnknown |
| T3b | Linear scan of large sources | internal/inventory/sql_scan_test.go::TestScanSourceLargeFileIsLinear, internal/inventory/sql_scan_test.go::TestScanSourceSkipsNonSourceFiles |
| T4 | Source snapshot of a large file | internal/campaign/engine_snapshot_test.go::TestLargeSourceFileSnapshotted |
| T4b | Bundle build refuses what import refuses | internal/bundle/limits_test.go::TestBuildEnforcesImportLimits |
| T5 | Boot configuration | internal/boot/boot_test.go::TestSourceLimitsFromEnv |
| T6 | Windows DACL tests | internal/bundle/keyacl_windows_test.go::TestWindowsKeyCreatedByProductionPathIsAccepted, internal/bundle/keyacl_windows_test.go::TestWindowsKeyReadableByOthersIsRefused, internal/bundle/keyacl_windows_test.go::TestWindowsKeyWithOnlyTrustedPrincipalsIsAccepted |
| T7 | windows-latest CI job | ci.yml job `windows` |
| T8 | Docs and traceability | scripts/spec/check.py |
