# Checklist — NNN Feature title

<!-- Spec Kit "checklist" step. Tick an item only when it is true in the repository. -->

- [ ] Every rule in spec.md has a test written first (or the reason it could not be).
- [ ] Boundary and deny cases are tested.
- [ ] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass.
- [ ] No execution path runs model-produced or bundle-supplied shell text.
- [ ] Traceability, compatibility matrix and CHANGELOG are updated.
- [ ] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap.
