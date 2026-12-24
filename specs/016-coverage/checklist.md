# Checklist — 016 Statement and branch coverage

- [x] Every rule in spec.md has a test written first (or the reason it could not be). Backfilled:
      the three bug fixes came with failing regression tests; the order of the other tests is not
      recorded.
- [x] Boundary and deny cases are tested: store faults at every call site, unparsable counts,
      unset policy fields, symlinked registry files.
- [x] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass.
- [x] No execution path runs model-produced or bundle-supplied shell text.
- [x] Traceability, compatibility matrix and CHANGELOG are updated.
- [ ] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap:
      the statement floors were measured in CI (run recorded in the thresholds file); the branch
      numbers are a local measurement in the CI configuration; lab-only paths are not measured.
