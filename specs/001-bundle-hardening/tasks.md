# Tasks

| # | Task | Tests |
|---|------|-------|
| T1 | `SourceLimits` and validation | internal/releases/registry_limits_test.go::TestSourceLimitsValidation |
| T2 | ReadTree analyses up to cap, oversized above | internal/releases/registry_limits_test.go::TestReadTreeCapBoundary, internal/releases/registry_limits_test.go::TestReadTreeTreeLimit |
| T3 | Inventory analyses a large file and reports one above the cap | internal/inventory/inventory_test.go::TestLargeSourceFileAnalysed, internal/inventory/inventory_test.go::TestOversizedSourceFileReportedAsUnknown |
| T4 | Source snapshot of a large file | internal/campaign/engine_snapshot_test.go::TestLargeSourceFileSnapshotted |
| T5 | Boot configuration | internal/boot/boot_test.go::TestSourceLimitsFromEnv |
| T6 | Windows DACL tests | internal/bundle/keyacl_windows_test.go::TestWindowsKeyCreatedByProductionPathIsAccepted, internal/bundle/keyacl_windows_test.go::TestWindowsKeyReadableByOthersIsRefused, internal/bundle/keyacl_windows_test.go::TestWindowsKeyWithOnlyTrustedPrincipalsIsAccepted |
| T7 | windows-latest CI job | ci.yml job `windows` |
| T8 | Docs and traceability | scripts/spec/check.py |
