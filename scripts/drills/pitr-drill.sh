#!/usr/bin/env bash
# Point-in-time recovery drill of the team profile's metadata PostgreSQL (RL-NFR-11, Master §17).
#
#  1. MinIO (pinned, compose.team.yaml) and PostgreSQL 17.6 with rolloutlab-walarchive
#     (deploy/docker/metadata-pitr.Dockerfile) archiving WAL with archive_timeout=$ARCHIVE_TIMEOUT s.
#  2. Base backup into the archive, then the control plane seeds a finished campaign and a signed
#     bundle (evidence in the S3 CAS) and a writer commits one tick per second.
#  3. At T1 an operator mistake deletes every campaign; ticks continue; then the server is killed
#     and its data volume deleted (lost host).
#  4. Restore A, end of archive: new volume, latest base backup, WAL replay. Achieved crash RPO =
#     last acknowledged tick - last restored tick; RTO = restore start -> accepting queries.
#  5. Restore B, point in time T1: same, with recovery_target_time=T1. The control plane verifies
#     the campaign, its result and the bundle (read from the S3 CAS, still trusted). Achieved RPO
#     at the target = T1 - last restored tick; no tick after T1 may exist.
#
# Prints the measurements; REPORT=1 also writes docs/benchmarks/pitr-drill.md. Everything it
# creates is removed on exit. Needs Docker (no socket mount) and the planner (scripts/dev/build-planner.sh).
set -euo pipefail
export MSYS_NO_PATHCONV=1
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
ARCHIVE_TIMEOUT="${ARCHIVE_TIMEOUT:-60}"
AFTER_MISTAKE="${AFTER_MISTAKE:-75}"   # seconds of ticks between the mistake and the crash
MINIO_IMAGE="$(sed -n 's/^ *image: \(cgr.dev\/chainguard\/minio@sha256:[0-9a-f]*\)$/\1/p' "$ROOT/deploy/compose/compose.team.yaml")"
PG_IMAGE="rolloutlab/metadata-pitr:drill"
ID="$$"
NET="rl-pitr-$ID"
WORK="$(mktemp -d)"
KEY="rl-pitr-$ID"
SECRET="$(head -c 18 /dev/urandom | od -An -tx1 | tr -d ' \n')"
WRITER_PID=""
cleanup() {
  [ -n "$WRITER_PID" ] && kill "$WRITER_PID" >/dev/null 2>&1 || true
  docker rm -f "rl-pitr-minio-$ID" "rl-pitr-pg-$ID" "rl-pitr-pgA-$ID" "rl-pitr-pgB-$ID" >/dev/null 2>&1 || true
  docker volume rm "rl-pitr-pg-$ID" "rl-pitr-pgA-$ID" "rl-pitr-pgB-$ID" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  docker run --rm -v "$(host "$WORK"):/w" alpine:3 sh -c 'rm -rf /w/*' >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
host() { (cd "$1" && (pwd -W 2>/dev/null || pwd)); }
trap cleanup EXIT
now() { date +%s.%N | cut -c1-14; }
secs() { awk -v a="$1" -v b="$2" 'BEGIN { printf "%.1f", b - a }'; }
[ -f "$ROOT/bin/rolloutlab-planner" ] || "$ROOT/scripts/dev/build-planner.sh"
mkdir -p "$WORK/home"

PITR_ENV=(-e ROLLOUTLAB_PITR_S3_ENDPOINT=http://minio:9000 -e ROLLOUTLAB_PITR_S3_BUCKET=rolloutlab-pitr
  -e ROLLOUTLAB_PITR_S3_CREATE_BUCKET=1 -e ROLLOUTLAB_PITR_S3_ACCESS_KEY="$KEY" -e ROLLOUTLAB_PITR_S3_SECRET_KEY="$SECRET")
CAS_ENV="-e ROLLOUTLAB_CAS_S3_ENDPOINT=http://minio:9000 -e ROLLOUTLAB_CAS_S3_BUCKET=rolloutlab-cas -e ROLLOUTLAB_CAS_S3_CREATE_BUCKET=1 \
  -e ROLLOUTLAB_CAS_S3_ACCESS_KEY=$KEY -e ROLLOUTLAB_CAS_S3_SECRET_KEY=$SECRET"
# Over TCP: the image's init server listens only on the socket, so it is never mistaken for ready.
psql_in() { docker exec -e PGPASSWORD=drill "$1" psql -h 127.0.0.1 -U postgres -d rolloutlab -qAt -v ON_ERROR_STOP=1 -c "$2"; }
wait_ready() { # $1 container: accepting connections and out of recovery
  for _ in $(seq 1 600); do
    if [ "$(psql_in "$1" 'select pg_is_in_recovery()' 2>/dev/null || true)" = f ]; then return 0; fi
    if [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" != true ]; then docker logs "$1" | tail -30 >&2; return 1; fi
    sleep 0.5
  done
  docker logs "$1" | tail -30 >&2; return 1
}
run_phase() { # $1 pg container, $2 phase
  GO_DOCKER_ARGS="--network $NET -v $(host "$WORK"):/drill -e ROLLOUTLAB_DRILL_HOME=/drill/home -e ROLLOUTLAB_DRILL_PHASE=$2 $CAS_ENV \
    -e ROLLOUTLAB_PLANNER=/src/bin/rolloutlab-planner -e ROLLOUTLAB_TEST_PG_DSN=postgres://postgres:drill@$1:5432/rolloutlab?sslmode=disable" \
    "$ROOT/scripts/dev/go.sh" go test ./internal/boot/ -run '^TestRestoreDrill$' -count=1 -v
}
# Server flags shared by every instance.
PG_FLAGS=(postgres -c wal_level=replica -c "archive_timeout=$ARCHIVE_TIMEOUT" -c "restore_command=rolloutlab-walarchive fetch %f %p")

echo "== build $PG_IMAGE and start MinIO ($MINIO_IMAGE)"
docker build -q -f "$(host "$ROOT")/deploy/docker/metadata-pitr.Dockerfile" -t "$PG_IMAGE" "$(host "$ROOT")" >/dev/null
docker network create "$NET" >/dev/null
docker run -d --name "rl-pitr-minio-$ID" --network "$NET" --network-alias minio \
  -e MINIO_ROOT_USER="$KEY" -e MINIO_ROOT_PASSWORD="$SECRET" "$MINIO_IMAGE" server /data --address :9000 >/dev/null

echo "== primary with WAL archiving"
docker volume create "rl-pitr-pg-$ID" >/dev/null
docker run -d --name "rl-pitr-pg-$ID" --network "$NET" -v "rl-pitr-pg-$ID:/var/lib/postgresql/data" \
  -e POSTGRES_PASSWORD=drill -e POSTGRES_DB=rolloutlab "${PITR_ENV[@]}" "$PG_IMAGE" \
  "${PG_FLAGS[@]}" -c archive_mode=on -c "archive_command=rolloutlab-walarchive push %p %f" >/dev/null
wait_ready "rl-pitr-pg-$ID"

echo "== base backup"
docker exec "rl-pitr-pg-$ID" bash -c 'set -euo pipefail; d="$(mktemp -d)"; pg_basebackup -U postgres -D "$d" -Ft -X none --checkpoint=fast; rolloutlab-walarchive base-push < "$d/base.tar"; rm -rf "$d"'

echo "== seed: finished campaign and signed bundle (evidence in the S3 CAS), then ticks"
run_phase "rl-pitr-pg-$ID" seed
psql_in "rl-pitr-pg-$ID" "CREATE TABLE drill_ticks (id bigserial PRIMARY KEY, t timestamptz NOT NULL DEFAULT clock_timestamp())"
: > "$WORK/ticks.log"
( while :; do psql_in "rl-pitr-pg-$ID" "INSERT INTO drill_ticks DEFAULT VALUES RETURNING id, extract(epoch from t)" >> "$WORK/ticks.log" 2>/dev/null || true; sleep 1; done ) &
WRITER_PID=$!
sleep 20
T1="$(psql_in "rl-pitr-pg-$ID" "SELECT clock_timestamp()::text")"
T1E="$(psql_in "rl-pitr-pg-$ID" "SELECT extract(epoch from '$T1'::timestamptz)")"
sleep 2
echo "== operator mistake after T1=$T1: DELETE FROM campaigns"
psql_in "rl-pitr-pg-$ID" "DELETE FROM campaigns" >/dev/null
sleep "$AFTER_MISTAKE"
echo "== disaster: primary killed, data volume deleted"
docker kill -s KILL "rl-pitr-pg-$ID" >/dev/null
kill "$WRITER_PID"; WRITER_PID=""
docker rm -f "rl-pitr-pg-$ID" >/dev/null
docker volume rm "rl-pitr-pg-$ID" >/dev/null
LAST="$(grep -E '^[0-9]+\|' "$WORK/ticks.log" | tail -1)"
LAST_ID="${LAST%%|*}"; LAST_T="${LAST##*|}"

restore() { # $1 name, extra server flags...
  local name="$1"; shift
  docker volume create "rl-pitr-$name-$ID" >/dev/null
  docker run --rm --user postgres --network "$NET" -v "rl-pitr-$name-$ID:/var/lib/postgresql/data" "${PITR_ENV[@]}" --entrypoint bash "$PG_IMAGE" -c \
    'set -euo pipefail; chmod 700 "$PGDATA"; rolloutlab-walarchive base-fetch latest | tar -x -C "$PGDATA"; touch "$PGDATA/recovery.signal"'
  # The restored servers do not archive: the drill must not fork the archive it measures.
  docker run -d --name "rl-pitr-$name-$ID" --network "$NET" -v "rl-pitr-$name-$ID:/var/lib/postgresql/data" "${PITR_ENV[@]}" "$PG_IMAGE" \
    "${PG_FLAGS[@]}" -c archive_mode=off "$@" >/dev/null
  wait_ready "rl-pitr-$name-$ID"
}

echo "== restore A: end of archive"
a0="$(now)"
restore pgA
a1="$(now)"
A_MAX="$(psql_in "rl-pitr-pgA-$ID" "SELECT coalesce(max(id),0) || '|' || coalesce(extract(epoch from max(t)),0) FROM drill_ticks")"
A_ID="${A_MAX%%|*}"; A_T="${A_MAX##*|}"
A_CAMPAIGNS="$(psql_in "rl-pitr-pgA-$ID" "SELECT count(*) FROM campaigns")"
RTO_A="$(secs "$a0" "$a1")"; RPO_A="$(secs "$A_T" "$LAST_T")"
echo "restore A: RTO ${RTO_A}s; last acknowledged tick #$LAST_ID, last restored #$A_ID: crash RPO ${RPO_A}s ($((LAST_ID - A_ID)) ticks lost); campaigns after replaying the mistake: $A_CAMPAIGNS"
docker rm -f "rl-pitr-pgA-$ID" >/dev/null

echo "== restore B: point in time $T1"
b0="$(now)"
restore pgB -c "recovery_target_time=$T1" -c recovery_target_action=promote
B_MAX="$(psql_in "rl-pitr-pgB-$ID" "SELECT coalesce(max(id),0) || '|' || coalesce(extract(epoch from max(t)),0) FROM drill_ticks")"
B_T="${B_MAX##*|}"
B_AFTER="$(psql_in "rl-pitr-pgB-$ID" "SELECT count(*) FROM drill_ticks WHERE t > '$T1'::timestamptz")"
EXPECT_B="$(awk -F'|' -v t="$T1E" '$2 <= t' "$WORK/ticks.log" | wc -l | tr -d ' ')"
B_COUNT="$(psql_in "rl-pitr-pgB-$ID" "SELECT count(*) FROM drill_ticks")"
run_phase "rl-pitr-pgB-$ID" verify
b1="$(now)"
RTO_B="$(secs "$b0" "$b1")"; RPO_B="$(secs "$B_T" "$T1E")"
[ "$B_AFTER" = 0 ] || { echo "restore B contains $B_AFTER ticks after the target" >&2; exit 1; }
[ "$B_COUNT" = "$EXPECT_B" ] || { echo "restore B has $B_COUNT ticks, $EXPECT_B were acknowledged before the target" >&2; exit 1; }
echo "restore B: RTO ${RTO_B}s (including control-plane verification); RPO at the target ${RPO_B}s; $B_COUNT/$EXPECT_B ticks before T1, none after; campaign, result and bundle verified"
echo "== drill passed (targets: RPO <= 900 s, RTO <= 7200 s)"

if [ "${REPORT:-0}" = 1 ]; then
  cat > "$ROOT/docs/benchmarks/pitr-drill.md" <<MD
# Point-in-time recovery drill (RL-NFR-11)

Run with \`scripts/drills/pitr-drill.sh\` on $(date -u +%Y-%m-%d): PostgreSQL 17.6 with
\`rolloutlab-walarchive\` (\`deploy/docker/metadata-pitr.Dockerfile\`), MinIO from
\`deploy/compose/compose.team.yaml\`, \`archive_timeout=$ARCHIVE_TIMEOUT\`, single Docker host.

| Step | Result |
|---|---|
| Archive | base backup, then continuous WAL archiving to the \`rolloutlab-pitr\` bucket |
| Load | finished campaign + signed bundle (evidence in the S3 CAS), one committed tick per second |
| Mistake | \`DELETE FROM campaigns\` 2 s after T1 |
| Disaster | primary killed (SIGKILL) and its volume deleted $AFTER_MISTAKE s after the mistake |
| Restore A (end of archive) | **RTO $RTO_A s**; **crash RPO $RPO_A s** ($((LAST_ID - A_ID)) of $LAST_ID acknowledged ticks lost); the mistake is replayed ($A_CAMPAIGNS campaigns) |
| Restore B (to T1) | **RTO $RTO_B s** including control-plane verification; **RPO at the target $RPO_B s**; $B_COUNT/$EXPECT_B ticks before T1, none after; campaign, result digest and bundle verified, bundle still trusted |

The crash RPO is bounded by \`archive_timeout\` plus the upload time of the last segment; the
reference \`archive_timeout=60\` keeps it far below the 15-minute target. The drill covers the
reference metadata size; replay time grows with the WAL volume since the last base backup.
MD
fi
