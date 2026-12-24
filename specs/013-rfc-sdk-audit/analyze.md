# Analyze — 013 RFCs, SDK/OpenAPI conformance, MCP App, audit scope

- Backfilled: this folder was written after PR #24 was merged, from its commit messages, diff and
  `docs/specifications/traceability.yaml`; SD-03 asks for it before coding.
- IDs used: SD-01, SD-03, SD-04, SD-10, RL-FR-07, RL-FR-26, RL-FR-29, RL-FR-30, RL-FR-33, RL-FR-35,
  RL-NFR-19; all exist in traceability.yaml. PR #24 touched SD-01, SD-04, SD-10, SD-11, RL-NFR-19,
  RL-T-15, RL-FR-07, RL-FR-26, RL-FR-29, RL-FR-30, RL-FR-33 and RL-FR-35; the SD-11 and RL-T-15
  edits were corrections of stale statements and are not part of this feature.
- Coverage: scenarios 1–2 map to T-013-01 and T-013-03, 3–5 to T-013-05..07, 6 to T-013-08, 7 to
  T-013-10, 8 to T-013-11. Every done task names files and tests that exist.
- Weak evidence, stated plainly: the RFC task (T-013-03) has no behavioural test, only CI job
  `spec` (`just spec-check`, which checks that traceability artifact paths exist). No test
  asserts the operator Role verbs; TestReconcile checks that only the namespaced rehearsalruns
  resource is touched and CI job `deploy-config` renders the chart with the operator enabled.
- Conflicts: the technical specification (private) still names Temporal, Z3, Tailwind/TanStack Query/React Flow/pnpm and
  controller-runtime; the RFCs propose the change, nothing is decided.
- Gaps (copied from traceability):
  - SD-01 (two gaps):
    - "Constitution and technical specification revision are drafts until the owner approves them;
      the technical specification 8.4 irreversibility rule and the enumerationIncomplete planner gap (RL-FR-07,
      RL-FR-26) are implementation clarifications that have not had an explicit owner review; RFC 0005 is
      the review packet."
    - "Technical specification §6/§10/§15 (private) still name Temporal, Z3, Tailwind/TanStack Query/React
      Flow/pnpm and controller-runtime; the deviations are proposed to the owner as RFCs 0001-0004 (status
      Proposed) and the technical specification is unchanged until the owner decides."
  - RL-NFR-19: "No independent security review has been performed (owner action;
    docs/security/audit-scope.md is the hand-over pack)."
  - RL-FR-30 note: "Rendering in a specific MCP host has not been tested."
- Open assumptions: CI job `audit` covers Rust, npm and Python dependencies; Go dependencies are
  covered by govulncheck in the go job. Secret scanning and licence audit are not part of this PR.
