#!/usr/bin/env bash
# Start a throwaway PostgreSQL on a private docker network, run the given command in the Go
# toolchain container with ROLLOUTLAB_TEST_PG_DSN set, then remove everything. PG_IMAGE selects the
# server (default postgres:17.6-bookworm; PG_IMAGE=postgres:16.10-bookworm runs the PostgreSQL 16
# profile of the matrix, RL-NFR-16).
set -euo pipefail
export MSYS_NO_PATHCONV=1
NET="rl-test-$$"
PG="rl-test-pg-$$"
cleanup() { docker rm -f "$PG" >/dev/null 2>&1 || true; docker network rm "$NET" >/dev/null 2>&1 || true; }
trap cleanup EXIT
docker network create "$NET" >/dev/null
docker run -d --name "$PG" --network "$NET" -e POSTGRES_PASSWORD=test -e POSTGRES_DB=rolloutlab "${PG_IMAGE:-postgres:17.6-bookworm}" >/dev/null
for i in $(seq 1 60); do docker exec "$PG" pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done
sleep 1
GO_DOCKER_ARGS="${GO_DOCKER_ARGS:-} --network $NET -e ROLLOUTLAB_TEST_PG_DSN=postgres://postgres:test@$PG:5432/rolloutlab?sslmode=disable" \
  "$(dirname "$0")/go.sh" "$@"
