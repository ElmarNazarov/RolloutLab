# Tasks — 001 Bundle hardening

| ID | Status | Task | Requirements | Files | Tests | PR |
|---|---|---|---|---|---|---|
| T-001-01 | done | `SourceLimits` (file, tree, release) and validation | RL-FR-27, RL-T-02 | internal/releases/registry.go | internal/releases/registry_limits_test.go::TestSourceLimitsValidation | efff02e, 1ec21eb |
| T-001-02 | done | ReadTree analyses up to the cap, oversized above; exact tree boundary; drift above the cap | RL-FR-27, RL-FR-04, RL-T-02 | internal/releases/registry.go | internal/releases/registry_limits_test.go::TestReadTreeCapBoundary; internal/releases/registry_limits_test.go::TestReadTreeDefaultCap; internal/releases/registry_limits_test.go::TestReadTreeTreeLimitBoundary; internal/releases/registry_limits_test.go::TestOversizedFileChangeChangesDigest | efff02e, 1ec21eb |
| T-001-03 | done | Release-wide analysed byte budget | RL-FR-27, RL-T-02 | internal/releases/registry.go | internal/releases/registry_limits_test.go::TestReleaseSourceBudget | 1ec21eb |
| T-001-04 | done | Inventory analyses a large file and reports one above the cap | RL-FR-04, RL-FR-27 | internal/inventory/inventory.go | internal/inventory/inventory_test.go::TestLargeSourceFileAnalysed; internal/inventory/inventory_test.go::TestOversizedSourceFileReportedAsUnknown | efff02e |
| T-001-05 | done | Linear scan of large sources | RL-FR-04, RL-FR-27, RL-T-02 | internal/inventory/sql.go | internal/inventory/sql_scan_test.go::TestScanSourceLargeFileIsLinear; internal/inventory/sql_scan_test.go::TestScanSourceSkipsNonSourceFiles | b36e451 |
| T-001-06 | done | Source snapshot of a large file | RL-FR-10, RL-FR-27 | internal/releases/registry.go; internal/campaign/engine.go | internal/campaign/engine_snapshot_test.go::TestLargeSourceFileSnapshotted | efff02e |
| T-001-07 | done | Bundle build refuses what import refuses | RL-FR-27, RL-NFR-19 | internal/bundle/bundle.go | internal/bundle/limits_test.go::TestBuildEnforcesImportLimits | 7565f31 |
| T-001-08 | done | Boot configuration | RL-FR-27 | internal/boot/boot.go | internal/boot/boot_test.go::TestSourceLimitsFromEnv | efff02e, 1ec21eb |
| T-001-09 | done | Windows DACL tests | RL-FR-27 | internal/bundle/keyacl_windows.go; internal/bundle/keyacl_windows_test.go | internal/bundle/keyacl_windows_test.go::TestWindowsKeyCreatedByProductionPathIsAccepted; internal/bundle/keyacl_windows_test.go::TestWindowsKeyReadableByOthersIsRefused; internal/bundle/keyacl_windows_test.go::TestWindowsKeyWithOnlyTrustedPrincipalsIsAccepted | 4f99238 |
| T-001-10 | done | windows-latest CI job (ci.yml job `windows`, green since CI run 50779651067) | RL-FR-27 | .github/workflows/ci.yml | .github/workflows/ci.yml | 1fe3f98, #2 |
| T-001-11 | done | Docs and traceability | RL-FR-27, SD-03 | docs/compatibility.md; docs/guides/ci-integration.md; CHANGELOG.md; docs/specifications/traceability.yaml; specs/001-bundle-hardening/spec.md | scripts/spec/check.py | 73f2684, abdb39a |
