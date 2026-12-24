# Checklist — 013 RFCs, SDK/OpenAPI conformance, MCP App, audit scope

- [x] Every rule in spec.md has a test written first (or the reason it could not be). Backfilled:
      test order is not recorded; every delivered rule has a test (tasks.md), except the operator
      Role verbs (rendered by CI job deploy-config, no test asserts the verbs) and the RFC texts
      (documents, checked only for existence by `just spec-check`).
- [x] Boundary and deny cases are tested: uncovered operations, type differences, bounded
      evidence, plugin reads outside the root.
- [x] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass.
- [x] No execution path runs model-produced or bundle-supplied shell text.
- [x] Traceability, compatibility matrix and CHANGELOG are updated.
- [ ] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap:
      the MCP App has not been rendered in a real MCP host; the independent security review and
      the owner decisions on RFCs 0001–0005 are open.
