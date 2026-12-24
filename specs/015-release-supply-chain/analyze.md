# Analyze — 015 Signed release, SBOM, provenance

- Backfilled: this folder was written after PRs #12, #18, #25 and #32 were merged, from their commit
  messages, diffs and traceability; SD-03 asks for it before coding.
- IDs used: SD-03, SD-11, RL-FR-36, RL-NFR-19; all exist in traceability.yaml.
- Coverage: scenarios 1–2 map to T-015-01, 3 to T-015-02, 4 to T-015-03, 5 to T-015-04, 6 to
  T-015-05, 7 to T-015-06. Every done task names files and tests that exist.
- Weak evidence, stated plainly: signing, SBOM generation, provenance and signature verification
  (T-015-03) have no unit test; the evidence is the release run itself (traceability RL-FR-36:
  "release run 50929188037 (all jobs green, 60 release files)" for v0.1.0). T-015-05 is a document
  plus that run. T-015-06 is checked by CI job `deploy-config` (image build and `doctor`), not by a
  test of the base image.
- Conflicts: none with the constitution (private); SD-11 holds (the release runs only on an owner-pushed tag).
- Gaps (copied from traceability RL-NFR-19):
  - "No independent security review has been performed (owner action; docs/security/audit-scope.md
    is the hand-over pack)."
  - "The published image ghcr.io/elmarnazarov/rolloutlab:0.1.0 still carries the Debian 12
    base-package CVEs until the owner tags and publishes v0.1.1 (prepared on feat/security-0.1.1);
    the 0.1.1 build keeps one high glibc finding (CVE-2026-146838) with no Debian fix yet, and its
    static busybox (debug variant, needed by the documented shell steps) is not covered by trivy."
  - "The upgraded example images have not been rebuilt and the Docker lab suites have not been
    re-run against them yet; the example runtime base images (debian:12.12-slim,
    node:22.21.1-bookworm-slim) are unchanged."
- Additional gaps: CI has no secret scanning and no licence audit (only govulncheck, cargo audit,
  npm audit and pip-audit); the v1 freeze and a verified clean install of signed v1 artifacts are
  open.
- Open assumptions: the repository has tag `v0.1.1` on the PR #32 merge commit and the install and
  verify guides use 0.1.1, so the first half of the second RL-NFR-19 gap looks stale; whether the
  0.1.1 release run finished and published every file is not recorded in traceability.
