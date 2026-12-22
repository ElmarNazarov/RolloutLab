# RFC 0002: Built-in finite solver with SMT-LIB export instead of a bundled Z3 helper

- Requirements affected: RL-FR-09, RL-T-07, RL-NFR-03, SD-10
- Status: Proposed (awaiting owner decision; nothing in the Master changes until the owner approves, SD-01, SD-10, Master §16)
- Related ADR: [ADR 0004](../adr/0004-builtin-finite-solver-with-smtlib-export.md)
- Date: 2026-12-22

## Context

Master §6 names "Z3 via isolated solver helper with time/memory limits". The implementation
(`crates/solver-protocol`) encodes every guard and mixed-version window question once, answers it
with a built-in exhaustive engine up to a variable cap (above it the answer is `UNKNOWN`), exports
the same question as SMT-LIB 2 for audit, and calls an external SMT solver binary (for example Z3)
when one is configured. Answers are cross-checked against the transition reducer on enumerated
states. ADR 0004 records the decision; the Master text was not changed.

## Master text affected

§6, paragraph "Use modular monorepo …", sentence "Z3 via isolated solver helper with time/memory
limits; finite model and constraints, solver proofs not equivalent to runtime tests."

## Proposed Master change

```diff
-Z3 via isolated solver helper with time/memory limits; finite model and constraints, solver proofs not equivalent to runtime tests.
+Constraint questions are encoded once and answered by a built-in exhaustive finite solver up to a
+declared variable cap (above it UNKNOWN), exported as SMT-LIB 2 for audit, and optionally sent to
+an external SMT solver (for example Z3) run as an isolated process with time/memory limits; answers
+are cross-checked against the transition reducer; finite model and constraints, solver proofs not
+equivalent to runtime tests.
```

## Rationale

- The questions are small boolean problems over a finite model (versions × schema features ×
  guards). Exhaustive evaluation within a cap is exact; above it the result is `UNKNOWN` and becomes a
  coverage gap, so nothing is approximated silently (RL-FR-09).
- No native dependency in the planner binary: the planner builds for five platforms from one Rust
  toolchain (release workflow) and replays byte-for-byte from a bundle.
- The SMT-LIB export keeps the audit property the Master wanted from Z3: anyone can re-check a
  question with any SMT solver.

## Alternatives

1. Bundle Z3 as a required helper: large native dependency per platform, licence and supply-chain
   surface, and a second process to sandbox.
2. Z3 through FFI: shares the planner's address space, contradicting ADR 0001 isolation.

## Consequences

- Instances above the cap are `UNKNOWN` unless an external solver is configured; the cap is visible
  in coverage gaps.
- If rejected: a pinned Z3 helper becomes mandatory, with time/memory limits, packaging for every
  release platform, and its own conformance tests against the built-in engine.

## Tests

Existing: `crates/solver-protocol/src/lib.rs` (`builtin_reports_unknown_above_cap`,
`smtlib_is_well_formed`, `variable_names_are_injective`, `missing_external_solver_falls_back_to_builtin`,
mixed-window tests) and `crates/planner/tests/planner_acceptance.rs::rl_t_07_exhaustive_small_graph_matches_bounded_planner`.
