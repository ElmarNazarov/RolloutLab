# RFC 0005: SD-01 review packet — irreversibility rule (§8.4) and the enumerationIncomplete gap (§8.2)

- Requirements affected: RL-FR-07, RL-FR-09, RL-FR-26, RL-NFR-05, SD-01
- Status: Proposed (awaiting owner decision: approve, reject or amend each of the two items)
- Date: 2026-12-22

Both rules are already implemented and already appear in the Master as paragraphs marked
"implementation clarification; awaiting owner approval, SD-01". This packet lets the owner decide
in one read. Approving changes only the marker in the Master; rejecting reopens the code.

## Decision requested

| # | Item | Options |
|---|---|---|
| A | §8.4 irreversibility rule | approve as worded below / amend / reject |
| B | §8.2 `enumerationIncomplete` coverage gap | approve as worded below / amend / reject |

## A. Irreversibility rule (§8.4)

### Rule as implemented

A migration is an **irreversible barrier** when any clause holds:

1. it **removes** anything (dropped columns, tables or other features), with or without an approved
   rollback;
2. it has **no approved rollback** and is a **backfill into a column that existed before the release**
   (it overwrites pre-existing data);
3. it has **no approved rollback**, uses an **opaque adapter** (recipe kind neither `sql` nor
   `backfill`) and its inventory view yields **no adds and no removes** (structural effect unknown).

Everything else stays reversible: additive changes, backfills into columns created by the same
release, opaque adapters whose view yields adds only, and any non-removing migration with an
approved rollback. Two hard checks back the rule: a migration with non-empty `removes` cannot
declare `irreversible: false` (rejected by the Rust `validate()` and by the IR JSON Schema), and a
destructive or unparsed down script is never `ROLLBACK_TESTED`.

Code: `internal/compiler/ir.go` (`irreversible`), `crates/ir/src/model.rs` (`is_irreversible`),
`crates/ir/src/validate.rs`, `schemas/ir/ir.v1.schema.json`, `internal/rehearsal` recovery ladder.

### Examples

| Migration | Rollback approved | Barrier | Clause |
|---|---|---|---|
| `ALTER TABLE orders DROP COLUMN legacy` | either | yes | 1 |
| backfill `orders.status` (column in the old schema) | no | yes | 2 |
| backfill `orders.status` (column in the old schema) | yes | no | — |
| backfill `orders.shipping` (column added by this release) | no | no | — |
| plugin adapter, view yields nothing | no | yes | 3 |
| plugin adapter, view yields nothing | yes | no | — |
| plugin adapter whose SQL view adds a column | no | no | — |
| `ALTER TABLE orders ADD COLUMN shipping` | no | no | — |

What the barrier changes: candidates are ranked "irreversible barriers latest" (§8.2), the recovery
boundary in results and MCP (`get_recovery_boundary`) is the first barrier step, and policy
`requireRollbackBeforeBarrier` excludes plans with a non-rollback-safe step before it.

### Tests that exercise it

- `internal/compiler/irreversible_test.go::TestIrreversibilityRuleClauses` (each clause and each
  exception above)
- `internal/compiler/compiler_test.go::TestMigrationIrreversibilityFromInventory`
- `crates/ir/tests/ir_properties.rs::removing_migration_cannot_claim_reversible`
- `internal/compiler/schema_test.go::TestIRValidatesAgainstSchema` (case "removes with irreversible false")
- `internal/rehearsal/recovery_test.go::TestReversalLoss`,
  `internal/rehearsal/recovery_test.go::TestRecoveryLadderDestructiveReverseAndInfraErrors`
- `crates/planner/tests/planner_acceptance.rs::rollback_policy_does_not_crowd_out_compliant_plan_with_por`

### Points the owner may want to amend

- A `sql` recipe with no parsed effects is not caught by clause 3; unparsed SQL is reported as an
  inventory unknown (a coverage gap, so a strict gate blocks) rather than as a barrier.
- Clause 2 trusts the approved rollback: an approved down script for an overwriting backfill makes
  it reversible in the model; the lab still has to observe the rollback (`ROLLBACK_TESTED`).

### Proposed Master wording

```diff
-Irreversibility rule (implementation clarification, RL-FR-07, RL-FR-26; awaiting owner approval, SD-01). A migration is an irreversible barrier if …
+Irreversibility rule (RL-FR-07, RL-FR-26; approved by the owner on <date>, RFC 0005). A migration is an irreversible barrier if …
```

The rest of the paragraph stays word for word as in the Master today.

## B. `enumerationIncomplete` coverage gap (§8.2)

### Rule as implemented

When a goal state is reachable in the explored graph under every constraint and policy but **no
candidate survived enumeration** (path-expansion budget exhausted, candidate cap hit, or candidates
pruned by policy), the planner:

- returns model verdict `INCONCLUSIVE`, never `NO_MODEL_PLAN`;
- adds coverage gap `{kind: "enumerationIncomplete", subject: "candidates"}` whose detail states the
  number of expansions, whether the budget was exhausted, whether the cap was hit and how many
  candidates policy pruned;
- emits no `CODE_CHANGE_REQUIRED` proposals (a plan may exist; the search did not finish).

Code: `crates/planner/src/lib.rs` (verdict selection and gap, near `enumeration_incomplete`).

### Why

Without the gap, a reachable goal with an empty candidate list would read as "no plan exists"
(`NO_MODEL_PLAN`), a false negative that could push a user toward an unnecessary code change.
`INCONCLUSIVE` with a stated reason is the honest verdict (constitution principle 9; RL-NFR-05).

### Example

IR with `budget.maxPathExpansions = 1`: one expansion cannot reach the goal, the goal is reachable
in the explored graph, no candidate exists. Result: verdict `INCONCLUSIVE`, candidates `[]`, gap
`enumerationIncomplete` with detail "… (1 expansions, budget exhausted: true, cap hit: false,
policy-pruned: 0)".

### Tests that exercise it

- `crates/planner/tests/planner_acceptance.rs::inconclusive_without_candidates_explains_itself`
- `crates/planner/tests/planner_acceptance.rs::path_budget_exhaustion_is_inconclusive_not_no_plan`
- `crates/planner/tests/planner_acceptance.rs::rl_t_09_budget_truncation_is_inconclusive_not_pass`

### Proposed Master wording

```diff
-Planner coverage gap `enumerationIncomplete` (subject `candidates`; implementation clarification; awaiting owner approval, SD-01): emitted when …
+Planner coverage gap `enumerationIncomplete` (subject `candidates`; approved by the owner on <date>, RFC 0005): emitted when …
```

The rest of the paragraph stays word for word.

## Consequences

- Approve: the two Master paragraphs lose the "awaiting owner approval" marker; traceability SD-01
  keeps `awaiting-owner` only for the Constitution and Master revision approval as a whole.
- Reject A: the barrier definition reverts to "removes anything" only; clauses 2 and 3 and their tests
  are removed, and plans that overwrite pre-existing data without rollback rank like additive ones.
- Reject B: the planner must choose another reporting for this case; it must still never return
  `NO_MODEL_PLAN` for a reachable goal (constitution principle 9), so a replacement wording is needed.
