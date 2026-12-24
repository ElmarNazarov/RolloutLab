# Checklist — 017 Deterministic IR contract order

- [x] Every rule in spec.md has a test written first (or the reason it could not be). The PR states
      that the conflicting case was MODEL_PASS before the fix; the recorded test order is not
      otherwise known (backfilled).
- [x] Boundary and deny cases are tested: conflicting and identical shapes, shuffled input order.
- [x] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass.
- [x] No execution path runs model-produced or bundle-supplied shell text.
- [x] Traceability, compatibility matrix and CHANGELOG are updated.
- [ ] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap:
      the RolloutBench lab replay has not been re-run after the fix.
