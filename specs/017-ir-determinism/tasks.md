# Tasks — 017 Deterministic IR contract order

| ID | Status | Task | Requirements | Files | Tests | PR |
|---|---|---|---|---|---|---|
| T-017-01 | done | Visit approved contracts in id order and sort per-version channels stably | RL-NFR-05; RL-FR-07 | internal/inventory/inventory.go | internal/inventory/determinism_test.go::TestBuildApprovedContractsDeterministic; internal/inventory/determinism_test.go::TestBuildSameChannelTwoContractsDeterministic | #29 |
| T-017-02 | done | Guard every RolloutBench lab case and the reported case against IR nondeterminism | RL-NFR-05 | internal/inventory/inventory.go | internal/benchlab/ir_determinism_test.go::TestCaseIRDigestDeterministic; internal/benchlab/ir_determinism_test.go::TestReportedCaseReplayMatchesCampaign | #29 |
| T-017-03 | done | Seeded property test over the reference examples with random extra approved contracts | RL-NFR-05; RL-FR-07 | internal/inventory/inventory.go | internal/compiler/digest_stability_test.go::TestReferenceExamplesIRDigestStable | #29 |
| T-017-04 | done | Conflicting same-channel shapes become an UNKNOWN naming both contracts; never a pass | RL-FR-10; RL-NFR-05 | internal/inventory/inventory.go | internal/inventory/determinism_test.go::TestBuildChannelConflictIsUnknown; internal/inventory/determinism_test.go::TestBuildChannelNoConflict; internal/compiler/channel_conflict_test.go::TestChannelConflictBecomesModelUnknown; internal/campaign/channel_conflict_test.go::TestChannelConflictNeverPasses | #29 |
| T-017-05 | done | Source-scan linearity judged by the time ratio for a 4x larger file | RL-FR-27 | internal/inventory/sql_scan_test.go | internal/inventory/sql_scan_test.go::TestScanSourceLargeFileIsLinear | #29 |
| T-017-06 | open | Re-run the RolloutBench lab replay on the current catalogue to confirm identical replays after the fix | RL-NFR-05 | benchmarks/results/lab/rolloutbench-lab-v1.json | — | — |
