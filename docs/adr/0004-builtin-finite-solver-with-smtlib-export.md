# 0004 Built-in finite solver, SMT-LIB export, optional external solver

Status: accepted (RL-FR-09, RL-T-07)

**Context.** Guard and mixed-version window questions are small boolean problems; bundling an SMT
solver adds a large native dependency.

**Decision.** `solver-protocol` encodes questions once, answers them with a built-in exhaustive
engine up to a cap (above it: `UNKNOWN`), exports SMT-LIB for audit, and can call an external
solver binary when configured. Answers are cross-checked against the reducer on enumerated states.

**Consequences.** Deterministic, dependency-free default; large instances are reported as
`UNKNOWN` instead of silently approximated.
