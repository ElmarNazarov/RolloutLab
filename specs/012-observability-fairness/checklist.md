# Checklist — 012 Metrics, fair queue, overload and alerts

- [x] Every rule in spec.md has a test written first (or the reason it could not be): claim order,
      admission, queue stats, overload problem, metrics registry; alerts by promtool unit tests.
- [x] Boundary and deny cases are tested: backlog full, backlog counting, cardinality bound, wrong
      label count, duplicate family, corruption on file and S3 CAS, Helm toggles without metrics.
- [x] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass.
- [x] No execution path runs model-produced or bundle-supplied shell text.
- [x] Traceability, compatibility matrix and CHANGELOG are updated.
- [ ] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap:
      Compose run compose-20261222T162743Z and kind CI run 51043144428 are recorded; several workers,
      a non-kind cluster and alerts on a live Prometheus are gaps.
