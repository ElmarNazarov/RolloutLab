# Decisions — 013 RFCs, SDK/OpenAPI conformance, MCP App, audit scope

- D1 (RFC 0001, ADR 0003): durable campaigns as a persisted state machine instead of Temporal —
  RFC 0001 (internal), docs/adr/0003-durable-campaigns-without-workflow-engine.md.
- D2 (RFC 0002, ADR 0004): built-in finite solver with SMT-LIB export instead of a Z3 helper —
  RFC 0002 (internal), docs/adr/0004-builtin-finite-solver-with-smtlib-export.md.
- D3 (RFC 0003, ADR 0006): minimal web stack (plain CSS, polling, npm) —
  RFC 0003 (internal), docs/adr/0006-minimal-web-stack.md.
- D4 (RFC 0004, ADR 0009): operator as a small polling reconciler without controller-runtime —
  RFC 0004 (internal), docs/adr/0009-operator-without-controller-runtime.md
  (ADR 0009 was added by PR #24).
- D5 (awaiting owner, RFC 0005): the §8.4 irreversibility rule and the §8.2 `enumerationIncomplete`
  gap as implemented — RFC 0005 (internal). All five RFCs have status Proposed;
  the technical specification is unchanged until the owner decides (SD-01, SD-10).
- D6 (reversible): SDK types are validated against the OpenAPI document and the result schema, not
  generated from them: the hand-written clients stay, drift fails the tests (SD-04).
- D7 (reversible): the MCP evidence viewer is optional and read-only: a static HTML view with a
  deny-by-default CSP that renders the tool result only (RL-FR-30).
- D8 (reversible): the security review in PR #24 is internal and says so
  (docs/security/internal-review-2026-12.md); the independent review is handed over as
  docs/security/audit-scope.md (RL-NFR-19).
