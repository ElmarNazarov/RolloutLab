#!/usr/bin/env bash
# Docker-level test of the S3 CAS and the WAL archive client against the pinned MinIO of the team
# profile (RL-NFR-20, RL-NFR-11): starts MinIO on a private network, runs TestS3CASMinIO in the
# pinned Go container on the same network, removes everything on exit. No Docker socket is mounted.
set -euo pipefail
export MSYS_NO_PATHCONV=1
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
MINIO_IMAGE="${MINIO_IMAGE:-$(sed -n 's/^ *image: \(cgr.dev\/chainguard\/minio@sha256:[0-9a-f]*\)$/\1/p' "$ROOT/deploy/compose/compose.team.yaml")}"
[ -n "$MINIO_IMAGE" ] || { echo "MinIO image not found in compose.team.yaml" >&2; exit 2; }
NET="rl-s3test-$$"
KEY="rl-test-$$"
SECRET="$(head -c 18 /dev/urandom | od -An -tx1 | tr -d ' \n')"
cleanup() { docker rm -f "rl-s3test-minio-$$" >/dev/null 2>&1 || true; docker network rm "$NET" >/dev/null 2>&1 || true; }
trap cleanup EXIT
docker network create "$NET" >/dev/null
docker run -d --name "rl-s3test-minio-$$" --network "$NET" --network-alias minio \
  -e MINIO_ROOT_USER="$KEY" -e MINIO_ROOT_PASSWORD="$SECRET" "$MINIO_IMAGE" server /data --address :9000 >/dev/null
GO_DOCKER_ARGS="--network $NET -e ROLLOUTLAB_TEST_S3_ENDPOINT=http://minio:9000 -e ROLLOUTLAB_TEST_S3_BUCKET=rolloutlab-test \
  -e ROLLOUTLAB_TEST_S3_KEY_PREFIX=cas -e ROLLOUTLAB_TEST_S3_ACCESS_KEY=$KEY -e ROLLOUTLAB_TEST_S3_SECRET_KEY=$SECRET" \
  "$ROOT/scripts/dev/go.sh" go test -count=1 -v -run '^(TestS3CASMinIO|TestArchiveMinIO)$' ./internal/storage/ ./internal/pitr/
