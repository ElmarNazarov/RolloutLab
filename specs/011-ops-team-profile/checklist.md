# Checklist — 011 Team profile operations

- [x] Every rule in spec.md has a test written first (or the reason it could not be): unit tests for
      the S3 CAS, archive, migrations, CLI guards and doc-step runner; the PITR drill is a script.
- [x] Boundary and deny cases are tested: corruption, mismatched metadata, wrong-sized objects,
      invalid WAL names, incomplete base backups, exit codes, manifest rejections, command guards.
- [x] No verdict is weakened: UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN never count as a pass.
- [x] No execution path runs model-produced or bundle-supplied shell text (the doc-step runner runs
      only the repository's own install guide).
- [x] Traceability, compatibility matrix and CHANGELOG are updated.
- [ ] Evidence that needs a lab, a cluster or CI is recorded with where it ran, or listed as a gap:
      MinIO tests and the PITR drill ran on a single Docker host and are recorded; the install-from-docs
      run result and an end-to-end start of the team overlay are not recorded (gaps in analyze.md).
