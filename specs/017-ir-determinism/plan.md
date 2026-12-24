# Plan — 017 Deterministic IR contract order

1. `internal/inventory/inventory.go`: sorted contract ids, stable channel sort, conflict detection
   producing an UNKNOWN that names both contract ids.
2. Tests: `internal/inventory/determinism_test.go` (repeated builds, same channel, conflict and no
   conflict), `internal/benchlab/ir_determinism_test.go` (shuffled lab cases, reported case replay),
   `internal/compiler/digest_stability_test.go` (seeded property over the reference examples),
   `internal/compiler/channel_conflict_test.go`, `internal/campaign/channel_conflict_test.go`;
   `internal/inventory/sql_scan_test.go` linearity by ratio.
3. Docs: traceability RL-NFR-05 and RL-FR-10.

Failure model: a conflict is an UNKNOWN -> MODEL_UNKNOWN for the supplied order -> campaign
INCONCLUSIVE; a nondeterministic digest fails the determinism tests.
