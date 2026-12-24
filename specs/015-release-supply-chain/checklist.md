# Checklist — 015 Signed release, SBOM, provenance

- [x] Every rule in spec.md has a test written first (or the reason it could not be). Backfilled:
      test order is not recorded; the release helper rules are tested in
      `scripts/release/test_release.py`; signing and SBOM steps are checked by the release run itself.
- [x] Boundary and deny cases are tested: malformed tag, each mismatched version, missing CHANGELOG
      section, unpinned actions, missing binary.
- [x] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass.
- [x] No execution path runs model-produced or bundle-supplied shell text.
- [x] Traceability, compatibility matrix and CHANGELOG are updated.
- [ ] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap:
      the v0.1.0 release run is recorded in traceability (RL-FR-36); the remaining RL-NFR-19 gaps
      are listed in analyze.md; secret scanning and licence audit are not in CI.
