# Plan — 015 Signed release, SBOM, provenance

1. `scripts/release/release.py`: `check` (tag, version strings, dated CHANGELOG), `notes`, `pins`,
   `package` (deterministic archives, `SHA256SUMS`); `scripts/release/build-go.sh` cross-compiles.
2. `.github/workflows/release.yml`: jobs check, planner (matrix), binaries, image (provenance, SBOM,
   cosign sign and attest, verify), release (syft SBOMs, cosign sign-blob and verify-blob, GitHub
   Release with the CHANGELOG section).
3. Tests: `scripts/release/test_release.py`; CI job `workflows` in `.github/workflows/ci.yml`
   (actionlint, pin check, release helper tests).
4. Docs: `docs/guides/verify-release.md`, README, CHANGELOG, traceability (PR #12); release
   recorded as published (PR #18).
5. 0.1.1 (PR #25): `deploy/docker/Dockerfile` runtime on distroless Debian 13 pinned by digest;
   versions bumped; internal review follow-up. PR #32: one macOS runner for both Darwin targets and
   0.1.1 notes.

Failure model: version mismatch, malformed tag, missing CHANGELOG section, unpinned action, missing
binary or failed signature verification -> the workflow fails before anything is published.
