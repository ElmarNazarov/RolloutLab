# RFCs

Behaviour changes not covered by an existing requirement, and deviations from the Master
specification, start here (SD-10, Master §16): copy `0000-template.md`, reference the affected
requirement IDs, describe the change, its tests and its compatibility impact, and wait for owner
approval. An RFC with status **Proposed** changes nothing in the Master; only the owner moves it to
Approved or Rejected.

| RFC | Title | Status | Summary |
|---|---|---|---|
| [0001](0001-durable-campaigns-instead-of-temporal.md) | Durable campaigns instead of Temporal | Proposed | Master §6/§15 name Temporal; campaigns run as a persisted state machine with leases and idempotency keys (ADR 0003). |
| [0002](0002-builtin-finite-solver-instead-of-z3.md) | Built-in finite solver instead of Z3 | Proposed | Master §6 names a Z3 helper; a built-in exhaustive solver answers up to a cap (else UNKNOWN), exports SMT-LIB and can call an external solver (ADR 0004). |
| [0003](0003-minimal-web-stack.md) | Minimal web stack | Proposed | Master §6/§10 name Tailwind, TanStack Query, React Flow and pnpm; the UI uses plain CSS, polling, accessible tables and npm (ADR 0006). |
| [0004](0004-operator-without-controller-runtime.md) | Operator without controller-runtime | Proposed | Master §6 names controller-runtime; the operator is a small polling reconciler with namespaced get/list and status patch rights (ADR 0009). |
| [0005](0005-sd01-irreversibility-and-enumeration-incomplete.md) | SD-01 packet: §8.4 irreversibility, §8.2 enumerationIncomplete | Proposed | Exact rules as implemented, examples, tests and Master wording for the owner's approve/reject decision. |
