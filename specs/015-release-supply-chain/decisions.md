# Decisions — 015 Signed release, SBOM, provenance

- D1 (reversible): keyless signing with cosign through GitHub OIDC (Sigstore bundle, extracted
  `.sig` and `.pem`) instead of a long-lived signing key: no secret to store or rotate.
- D2 (reversible): syft SPDX SBOMs per archive, per image platform and for the source tree, plus
  BuildKit provenance (mode=max) and SBOM attestations on the image.
- D3 (reversible): all actions pinned by commit SHA; actionlint pinned by digest in CI job `workflows`.
- D4 (awaiting owner): publishing is an owner action (SD-11): the workflow runs only on a pushed tag
  `vMAJOR.MINOR.PATCH`; v0.1.0 and v0.1.1 were tagged by the owner.
- D5 (reversible): the 0.1.1 runtime image uses the distroless `debug-nonroot` variant to keep a
  static busybox for the documented shell steps; trivy does not cover that busybox (RL-NFR-19).
- D6 (reversible, PR #32): both macOS planner targets are built on one macOS runner (x86_64
  cross-compiled on arm64) because hosted macOS capacity could block the release.
- No ADR or RFC covers the release process; none exists in docs/adr or among the internal RFCs for it.
