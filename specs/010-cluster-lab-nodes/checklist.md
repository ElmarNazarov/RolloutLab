# Checklist — 010 Dedicated lab nodes, node loss and retry

- [x] Every rule in spec.md has a test written first (or the reason it could not be): unit tests on a
      fake API server; the drills are scripted end-to-end steps in `scripts/dev/kind-e2e.sh`.
- [x] Boundary and deny cases are tested: missing label, missing taint, no Ready node, pod on a shared
      node, lost node, retry of a non-failed campaign, Helm render refusals.
- [x] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass.
- [x] No execution path runs model-produced or bundle-supplied shell text.
- [x] Traceability, compatibility matrix and CHANGELOG are updated (traceability, CHANGELOG, threat
      model and deployment guide).
- [x] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap:
      kind-e2e workflow run 51106270368 on main (PR #31); the real-cluster drills are listed as a gap.
