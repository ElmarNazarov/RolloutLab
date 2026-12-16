#!/usr/bin/env bash
# Timed backup/restore drill of the persistent profile (RL-NFR-11, Master §17): seed PostgreSQL and
# $ROLLOUTLAB_HOME with a finished campaign and a signed bundle, back up with pg_dump -Fc plus a
# data-dir snapshot (cas/, signing.key, plugins/, bootstrap-token), destroy both, restore into a
# fresh PostgreSQL and data dir, and verify the campaign, result and a still-trusted bundle.
# Prints RTO (restore start -> verified) and writes a report to docs/benchmarks/restore-drill.md
# when REPORT=1. Local only; everything it creates is removed on exit.
set -euo pipefail
export MSYS_NO_PATHCONV=1
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
PG_IMAGE="${PG_IMAGE:-postgres:17.6-bookworm}"
NET="rl-drill-$$"
WORK="$(mktemp -d)"
cleanup() {
  docker rm -f "rl-drill-pg1-$$" "rl-drill-pg2-$$" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  docker run --rm -v "$(cd "$WORK" && pwd -W 2>/dev/null || pwd):/w" alpine:3 sh -c 'rm -rf /w/*' >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT
host() { (cd "$1" && (pwd -W 2>/dev/null || pwd)); }
mkdir -p "$WORK/home" "$WORK/backup"
docker network create "$NET" >/dev/null

start_pg() {
  docker run -d --name "$1" --network "$NET" -e POSTGRES_PASSWORD=drill -e POSTGRES_DB=rolloutlab "$PG_IMAGE" >/dev/null
  for _ in $(seq 1 60); do docker exec "$1" pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done
  sleep 1
}
run_phase() { # $1 pg container, $2 phase
  GO_DOCKER_ARGS="--network $NET -v $(host "$WORK"):/drill -e ROLLOUTLAB_DRILL_HOME=/drill/home -e ROLLOUTLAB_DRILL_PHASE=$2 \
    -e ROLLOUTLAB_PLANNER=/src/bin/rolloutlab-planner -e ROLLOUTLAB_TEST_PG_DSN=postgres://postgres:drill@$1:5432/rolloutlab?sslmode=disable" \
    "$ROOT/scripts/dev/go.sh" go test ./internal/boot/ -run '^TestRestoreDrill$' -count=1 -v
}

echo "== seed"
start_pg "rl-drill-pg1-$$"
run_phase "rl-drill-pg1-$$" seed

echo "== backup"
t0=$(date +%s)
docker exec "rl-drill-pg1-$$" pg_dump -U postgres -Fc rolloutlab > "$WORK/backup/metadata.dump"
docker run --rm -v "$(host "$WORK"):/w" alpine:3 tar -C /w/home -czpf /w/backup/home.tgz .
t1=$(date +%s)
echo "backup took $((t1 - t0))s ($(du -h "$WORK/backup/metadata.dump" | cut -f1) dump, $(du -h "$WORK/backup/home.tgz" | cut -f1) data dir)"

echo "== disaster: database and data dir destroyed"
docker rm -f "rl-drill-pg1-$$" >/dev/null
docker run --rm -v "$(host "$WORK"):/w" alpine:3 sh -c 'rm -rf /w/home && mkdir /w/home' >/dev/null

echo "== restore"
r0=$(date +%s)
start_pg "rl-drill-pg2-$$"
docker exec -i "rl-drill-pg2-$$" pg_restore -U postgres -d rolloutlab --no-owner < "$WORK/backup/metadata.dump"
# Permissions are part of the backup: the signing key must come back 0600 or startup refuses it.
docker run --rm -v "$(host "$WORK"):/w" alpine:3 tar -C /w/home -xzpf /w/backup/home.tgz
run_phase "rl-drill-pg2-$$" verify
r1=$(date +%s)
rto=$((r1 - r0))
echo "== drill passed: RTO ${rto}s (target <= 7200s); RPO equals the backup interval (target <= 900s with a 15-minute pg_dump/WAL schedule)"
if [ "${REPORT:-0}" = 1 ]; then
  mkdir -p "$ROOT/docs/benchmarks"
  cat > "$ROOT/docs/benchmarks/restore-drill.md" <<MD
# Restore drill (RL-NFR-11)

Run with \`scripts/drills/restore-drill.sh\` on $(date -u +%Y-%m-%d) ($PG_IMAGE, single Docker host).

| Step | Result |
|---|---|
| Seed | project, finished model campaign, signed bundle in PostgreSQL + data dir |
| Backup | pg_dump -Fc + data-dir tarball in $((t1 - t0)) s |
| Disaster | database container and data dir deleted |
| Restore + verify | fresh PostgreSQL, pg_restore, data dir restored, campaign/result/bundle verified, bundle still trusted |
| **RTO measured** | **${rto} s** (target ≤ 2 h) |
| RPO | equals the backup interval; with the documented 15-minute schedule ≤ 15 min (writes after the last backup are lost) |

The drill covers the reference metadata size of a fresh install; restore time grows with the
database and CAS size and must be re-measured on the production-sized data set.
MD
fi
