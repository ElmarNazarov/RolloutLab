# 0001 Planner as an isolated Rust process with a JSON contract

Status: accepted (RL-FR-07, RL-FR-08, RL-FR-09, RL-NFR-03)

**Context.** State-space search must be deterministic, bounded and fast, and must not share memory
or credentials with the control plane.

**Decision.** The planner is a Rust binary (`rolloutlab-planner`) reading the versioned IR on
stdin and writing a versioned plan result on stdout. The Go compiler builds the IR, validates both
documents against JSON Schemas and enforces a wall-clock timeout and output size cap.

**Consequences.** The planner can be replayed byte-for-byte from a bundle; crashes and timeouts
surface as `INCONCLUSIVE`, never as a pass; Go and Rust evolve independently behind the schema.
One extra process per plan.

**Alternatives.** cgo/FFI (shared address space, harder isolation); planner in Go (weaker
property-testing ecosystem for the reducer and canonicalization).
