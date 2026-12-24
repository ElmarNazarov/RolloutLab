# Verifying a RolloutLab release

Every release is built by the tag-triggered workflow [`.github/workflows/release.yml`](../../.github/workflows/release.yml)
on GitHub-hosted runners (RL-FR-36). Nothing is signed with a stored key: each file and the container
image are signed **keyless** with [Sigstore cosign](https://docs.sigstore.dev/) using the workflow's
GitHub OIDC identity, and every signature is recorded in the public Rekor transparency log.

A valid signature proves that the file was produced by `release.yml` in `ElmarNazarov/RolloutLab`
for that exact tag. It does not prove that the software is safe for your use.

## What a release contains

For version `X.Y.Z` (tag `vX.Y.Z`):

| File | Content |
|---|---|
| `rolloutlab_X.Y.Z_<os>_<arch>.tar.gz` / `.zip` | `rolloutlab` (API, worker, MCP, CLI) and `rolloutlab-planner`; Linux archives also carry `rolloutlab-labproxy` (the lab delay proxy, found next to `rolloutlab`). Each archive also holds `LICENSE`, `README.md`, `CHANGELOG.md` and, from the first release after 0.1.1, `THIRD_PARTY_NOTICES.md` (the Go modules and Rust crates compiled into the binaries with their licences). Targets: `linux_amd64`, `linux_arm64`, `darwin_amd64`, `darwin_arm64`, `windows_amd64` |
| `SHA256SUMS` | SHA-256 of every archive, SBOM and the image reference |
| `*.spdx.json` | SPDX 2.3 SBOMs: one per archive, `rolloutlab_X.Y.Z_source.spdx.json` for every locked dependency of the source tree, `rolloutlab_X.Y.Z_image_linux_<arch>.spdx.json` per image platform |
| `rolloutlab_X.Y.Z_image.txt` | the pushed image reference with its digest (`ghcr.io/elmarnazarov/rolloutlab@sha256:...`) |
| `<file>.sigstore.json` | Sigstore bundle for `<file>`: signature, Fulcio certificate and Rekor inclusion proof |
| `<file>.sig`, `<file>.pem` | the same signature (base64) and signing certificate (PEM), extracted from the bundle |

The container image `ghcr.io/elmarnazarov/rolloutlab:X.Y.Z` (`linux/amd64`, `linux/arm64`) is
signed by digest, carries a cosign SPDX attestation per platform, and BuildKit provenance
(SLSA, `mode=max`) and SBOM attestations.

From the first release after 0.1.1, every archive and `SHA256SUMS` also have a SLSA build provenance
attestation (in-toto, made by [`actions/attest-build-provenance`](https://github.com/actions/attest-build-provenance)
and signed through Sigstore with the same workflow identity), stored with the repository's attestations
on GitHub rather than as a release file. Releases 0.1.0 and 0.1.1 predate it.

## Requirements

- [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) v3 or newer (the release
  workflow signs with v3.1.7 and writes Sigstore bundles in the current format);
- `sha256sum` (on macOS: `shasum -a 256`);
- for the image: `docker` (only for `docker buildx imagetools`);
- for the build provenance of the archives (step 5): the [GitHub CLI](https://cli.github.com/) `gh`
  2.49 or newer.

The commands below use these shell variables; set `VERSION` to the release you downloaded:

```sh
VERSION=0.1.1
IDENTITY="https://github.com/ElmarNazarov/RolloutLab/.github/workflows/release.yml@refs/tags/v$VERSION"
ISSUER="https://token.actions.githubusercontent.com"
```

## 1. Verify the checksum file

```sh
cosign verify-blob SHA256SUMS \
  --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER"
```

Expected output: `Verified OK`.

## 2. Verify the downloaded files against it

```sh
sha256sum --ignore-missing --check SHA256SUMS
```

Every file you downloaded must report `OK`.

## 3. Verify an archive or SBOM directly (optional)

Each file also has its own bundle:

```sh
FILE=rolloutlab_${VERSION}_linux_amd64.tar.gz
cosign verify-blob "$FILE" \
  --bundle "$FILE.sigstore.json" \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER"
```

To inspect who signed it, read the certificate:

```sh
openssl x509 -in "$FILE.pem" -noout -text | grep -A1 "Subject Alternative Name"
```

The subject alternative name must equal `$IDENTITY`.

## 4. Verify the container image

Always verify and run the image **by digest**. The digest is in `rolloutlab_${VERSION}_image.txt`
(itself covered by `SHA256SUMS`):

```sh
IMAGE="$(cat rolloutlab_${VERSION}_image.txt)"
cosign verify "$IMAGE" \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER"
```

The SPDX SBOM attestations:

```sh
cosign verify-attestation "$IMAGE" \
  --type spdxjson \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER" > /dev/null && echo "SBOM attestation verified"
```

The BuildKit provenance (build source, commit and parameters) and SBOM attached to the image index:

```sh
docker buildx imagetools inspect "$IMAGE" --format '{{ json .Provenance }}'
docker buildx imagetools inspect "$IMAGE" --format '{{ json .SBOM }}'
```

Then run that exact image:

```sh
docker run --rm -e ROLLOUTLAB_NO_LAB=1 "$IMAGE" doctor
```

## 5. Verify the build provenance of an archive (releases after 0.1.1)

`gh attestation verify` checks that the file's SHA-256 has a provenance attestation signed by this
repository's release workflow and prints the build it describes (workflow, commit, trigger):

```sh
FILE=rolloutlab_${VERSION}_linux_amd64.tar.gz
gh attestation verify "$FILE" \
  --repo ElmarNazarov/RolloutLab \
  --signer-workflow ElmarNazarov/RolloutLab/.github/workflows/release.yml \
  --source-ref "refs/tags/v$VERSION"
```

It must end with `✓ Verification succeeded!`. Add `--format json` to read the full SLSA predicate
(`buildDefinition.resolvedDependencies` names the commit the archive was built from). The same command
works on `SHA256SUMS`. To keep the attestation next to the file, `gh attestation download "$FILE" --repo
ElmarNazarov/RolloutLab` writes it as `sha256:<digest>.jsonl`; `gh attestation verify` accepts it with `--bundle`.

## If verification fails

Do not use the artifact. A failure means the file was changed after the release workflow signed it,
was not produced by `release.yml` for that tag, or was downloaded incompletely. Please report it as
described in [SECURITY.md](../../SECURITY.md).
