# Install from a release

This installs a published, signed RolloutLab release on a Linux host with Docker: download and
verify the release, pull the signed image, start the Compose reference install and run the first
campaign on the fictional warehouse example (RL-NFR-20, RL-T-30). To build from source instead,
see the [quick start](quickstart.md).

The CI job [`install-from-docs`](../../.github/workflows/install-from-docs.yml) runs every command
block marked `<!-- ci:run -->` on this page, in order, on a fresh GitHub-hosted runner, and fails
on the first step that does not work. That is evidence that the steps work on a clean host; it is
not an installation by an independent third party.

## Requirements

- Linux (amd64) with Docker Engine and the Compose v2 plugin (`docker compose`);
- [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) v3 or newer;
- `curl`, `tar`, `sha256sum` and `openssl`.

The Compose install mounts the Docker socket into the RolloutLab container, which is equivalent to
root on that host. Use it only on your own machine with repositories you trust.

## 1. Download

<!-- ci:run -->
```sh
VERSION=0.1.1
BASE="https://github.com/ElmarNazarov/RolloutLab/releases/download/v$VERSION"
IDENTITY="https://github.com/ElmarNazarov/RolloutLab/.github/workflows/release.yml@refs/tags/v$VERSION"
ISSUER="https://token.actions.githubusercontent.com"
for f in SHA256SUMS SHA256SUMS.sigstore.json "rolloutlab_${VERSION}_linux_amd64.tar.gz" "rolloutlab_${VERSION}_image.txt"; do
  curl -fsSLO "$BASE/$f"
done
```

## 2. Verify the signature and the checksums

<!-- ci:run -->
```sh
cosign verify-blob SHA256SUMS \
  --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER"
sha256sum --ignore-missing --check SHA256SUMS
```

`cosign` prints `Verified OK` and every downloaded file reports `OK`. More checks (per-file
bundles, SBOM attestations, provenance) are in [Verifying a release](verify-release.md).

## 3. The CLI (optional)

<!-- ci:run -->
```sh
tar -xzf "rolloutlab_${VERSION}_linux_amd64.tar.gz"
"./rolloutlab_${VERSION}_linux_amd64/rolloutlab" --version
```

Put that directory on your `PATH` to use `rolloutlab` and `rolloutlab-planner` natively. The lab
worker itself must run inside a container (next steps).

## 4. Verify and pull the image

<!-- ci:run -->
```sh
IMAGE="$(cat "rolloutlab_${VERSION}_image.txt")"   # ghcr.io/elmarnazarov/rolloutlab@sha256:...
cosign verify "$IMAGE" \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER" > /dev/null
docker pull "$IMAGE"
docker pull "ghcr.io/elmarnazarov/rolloutlab:$VERSION"
# The version tag must be the signed image.
test "$(docker image inspect --format '{{.Id}}' "ghcr.io/elmarnazarov/rolloutlab:$VERSION")" = \
     "$(docker image inspect --format '{{.Id}}' "$IMAGE")"
docker run --rm -e ROLLOUTLAB_NO_LAB=1 "$IMAGE" doctor
```

Always run the image by the digest you verified.

## 5. Start the Compose reference install

The Compose file, the secrets layout and the warehouse example come from the source archive of the
same tag. GitHub generates that archive; it is not signed, and nothing from it is executed except
the example's Docker builds in step 6.

<!-- ci:run -->
```sh
curl -fsSL "https://github.com/ElmarNazarov/RolloutLab/archive/refs/tags/v$VERSION.tar.gz" | tar -xz
cd "RolloutLab-$VERSION/deploy/compose"
# The Compose file names the control-plane image rolloutlab/rolloutlab:dev by default.
docker tag "$IMAGE" rolloutlab/rolloutlab:dev
mkdir -p secrets registries
chmod 700 secrets
openssl rand -hex 24 > secrets/metadata_password
printf 'postgresql://rolloutlab:%s@metadata:5432/rolloutlab?sslmode=disable' "$(cat secrets/metadata_password)" > secrets/metadata_dsn
chmod 644 secrets/metadata_password secrets/metadata_dsn
# Group that owns the Docker socket as seen inside a container (Docker Desktop: 0).
DOCKER_GID="$(docker run --rm --entrypoint stat -v /var/run/docker.sock:/var/run/docker.sock "$IMAGE" -c %g /var/run/docker.sock)"
export DOCKER_GID
docker compose up -d --no-build metadata rolloutlab
for _ in $(seq 1 60); do curl -fsS -o /dev/null http://127.0.0.1:8480/healthz && break; sleep 2; done
docker compose exec -T rolloutlab rolloutlab doctor --require-lab
```

`doctor --require-lab` must report `metadata-store: postgres` and a reachable lab runtime; exit
code 5 means the worker cannot reach Docker (check `DOCKER_GID`). The web UI is not part of the
release images; build it from source (`docker compose up -d web`) if you want it.

## 6. First campaign: the warehouse example

<!-- ci:run -->
```sh
cd ../..
docker build -q -t rolloutlab-example/warehouse-api:v1 examples/warehouse/app/v1
docker build -q -t rolloutlab-example/warehouse-api:v2 examples/warehouse/app/v2
docker pull -q postgres:17.6-bookworm
cd deploy/compose
docker compose exec -T rolloutlab sh -c \
  'cd /tmp && rolloutlab init wh && rolloutlab release pin --dir wh && rolloutlab rehearse --dir wh --spec release.yaml --approve' \
  | tee rehearse.txt
grep -q 'Verdict TESTED_PASS' rehearse.txt
```

Expected: the planned candidate is `TESTED_PASS` and the order proposed by the pull request is
`OBSERVED_UNSAFE` (the detected negative control). The [quick start](quickstart.md) explains each
step and what to do next (matrix, export, replay, gate).

## Stop or remove

```sh
docker compose down      # keeps the metadata volume
docker compose down -v   # also deletes the metadata and state volumes
```

For a team install (S3-compatible CAS, WAL archiving), see [Deployment](deployment.md) and
[point-in-time recovery](../operations/pitr.md); for upgrades, [Upgrades and rollback](../operations/upgrade.md).
