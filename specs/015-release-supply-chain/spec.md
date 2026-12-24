# 015 Signed release, SBOM, provenance (RL-FR-36, SD-11, RL-NFR-19)

Backfilled after delivery from PR #12 (with #18, #25 and #32); SD-03 asks for this folder before coding.

## Problem

Before PR #12 there was no release process: no tagged build, no checksums, no signatures, no SBOM
and no provenance, so a user could not verify what they install. RL-FR-36 asks for a published,
verifiable release; SD-11 requires that releases and pushes happen only under the owner's
authority; RL-NFR-19 asks that shipped images carry no known fixable vulnerabilities. The 0.1.0
image was built on `debian:bookworm-slim` and carried the Debian base-package CVEs.

## Requirements

- RL-FR-36: a tag-triggered release workflow that checks version consistency, builds the planner
  natively for linux amd64/arm64, darwin amd64/arm64 and windows amd64, cross-compiles the Go
  binaries, packages deterministic archives with `SHA256SUMS`, pushes a multi-arch image with
  BuildKit provenance and SBOM attestations, writes SPDX SBOMs with syft, signs every file and the
  image keyless with cosign through GitHub OIDC, verifies every signature in the run, and uses the
  CHANGELOG section as release notes; a verification guide for users.
- SD-11: the release runs only on a tag the owner pushes; agents never publish.
- RL-NFR-19: the 0.1.1 runtime image is distroless Debian 13 pinned by digest, still uid 10001.

## Acceptance scenarios

1. **Consistent versions.** Given a tag `vX.Y.Z`, when `scripts/release/release.py check` runs, then
   every version string (control plane, image default, crates, SDK manifests, Helm chart) and a dated
   CHANGELOG section must agree with it; each mismatch is reported.
2. **Malformed tag.** Given a tag that is not `vMAJOR.MINOR.PATCH`, then the check fails.
3. **Deterministic packages.** Given the same binaries, when the archives are packaged twice, then
   they are byte-identical and `SHA256SUMS` lists every archive; a missing binary fails the package.
4. **Signed and verified.** Given a release run, then every release file has a Sigstore bundle,
   `.sig` and `.pem`, the image is signed by digest with SPDX attestations, and the run verifies each
   signature against the release workflow identity before publishing.
5. **Pinned workflow.** Given `.github/workflows/release.yml`, then every action is pinned by commit
   SHA (tags and branches are flagged) and CI job `workflows` runs actionlint and the pin check.
6. **User verification.** Given `docs/guides/verify-release.md`, when a user runs its commands for
   0.1.1, then `cosign verify-blob` and the checksum comparison succeed only for the genuine files.
7. **Smaller runtime image.** Given the 0.1.1 Dockerfile, then the runtime stage is
   `gcr.io/distroless/cc-debian13:debug-nonroot` pinned by digest and CI job `deploy-config` builds it
   and runs `doctor`.

## Deny and edge cases

- A tag without a dated CHANGELOG section, or any version string that differs, stops the release.
- An action referenced by tag or branch fails the pin check.
- A signature that does not verify fails the run before the GitHub Release is created.
- No release, tag or push is made by an agent (SD-11).

## Non-goals

- Secret scanning and licence audit in CI (not delivered; see analyze.md).
- The v1 freeze and an independent verification of a clean install of v1.
- Fixing base-image CVEs that have no Debian fix.
