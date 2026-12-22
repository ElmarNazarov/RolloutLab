# Point-in-time recovery of the metadata database

The team Compose profile (`deploy/compose/compose.team.yaml`) archives the metadata PostgreSQL's
write-ahead log continuously to the S3-compatible store, so the database can be restored to any
moment covered by the archive (RL-NFR-11, Master §17 "optional PITR profile"). Evidence blobs are
in the S3 CAS bucket and are not part of this restore; the data directory (`signing.key`,
`plugins/`, `bootstrap-token`) is backed up as described in
[Operations](../guides/operations.md#backup-and-restore-procedure).

## How it works

- The metadata image (`deploy/docker/metadata-pitr.Dockerfile`) is the pinned PostgreSQL 17.6
  image plus `rolloutlab-walarchive`, built from this repository.
- `archive_command = 'rolloutlab-walarchive push %p %f'` uploads every completed WAL segment to
  the bucket `rolloutlab-pitr` with its SHA-256. An archived segment is never overwritten with
  different bytes. `archive_timeout=60` forces a segment switch at least every minute of activity,
  so at most about one minute of committed writes is not yet archived.
- `restore_command = 'rolloutlab-walarchive fetch %f %p'` verifies each segment before PostgreSQL
  replays it. A corrupt segment or an unreachable store stops recovery (exit status above 125)
  instead of being mistaken for the end of the archive.
- Base backups: `scripts/ops/pitr-basebackup.sh` runs `pg_basebackup` to a file and uploads it only
  when it is a complete data-directory tar. Run it from cron (daily is a reasonable default): the
  restore time grows with the WAL to replay since the last base backup.

Measured with `scripts/drills/pitr-drill.sh`: [docs/benchmarks/pitr-drill.md](../benchmarks/pitr-drill.md).

## Retention

Keep every WAL object newer than the oldest base backup you keep. The archive has no automatic
pruning; delete old base backups and the WAL before them with your object store's lifecycle rules
or client. Each base backup writes a `wal/<segment>.<offset>.backup` history object that names its
first required segment.

## Restore

Run from `deploy/compose` with `F="-f compose.yaml -f compose.team.yaml"`. Choose the target as a
PostgreSQL timestamp, for example the moment before an operator mistake or before an upgrade.

1. Stop RolloutLab and the metadata server, and move the damaged data aside:

   ```sh
   docker compose $F stop rolloutlab metadata
   docker compose $F rm -f metadata
   docker volume create rolloutlab_metadata_damaged
   docker run --rm -v rolloutlab_metadata:/from -v rolloutlab_metadata_damaged:/to alpine:3 cp -a /from/. /to/
   docker volume rm rolloutlab_metadata
   ```

2. Fetch the latest base backup into a fresh volume and request recovery (omit the two
   `recovery_target_*` lines to recover to the end of the archive):

   ```sh
   docker compose $F run --rm --no-deps --user postgres --entrypoint bash metadata -c '
     set -euo pipefail
     chmod 700 "$PGDATA"
     rolloutlab-walarchive base-fetch latest | tar -x -C "$PGDATA"
     touch "$PGDATA/recovery.signal"
     echo "recovery_target_time = '\''2026-12-22 10:15:00+00'\''" >> "$PGDATA/postgresql.auto.conf"
     echo "recovery_target_action = '\''promote'\''" >> "$PGDATA/postgresql.auto.conf"'
   ```

   To restore from an older base backup, list them with
   `docker compose $F run --rm --no-deps --entrypoint rolloutlab-walarchive metadata base-list`
   and pass that label instead of `latest`; it must be older than the target.

3. Start the metadata server, wait until it has left recovery, then clear the target:

   ```sh
   docker compose $F up -d metadata
   until [ "$(docker compose $F exec -T metadata psql -U rolloutlab -d rolloutlab -tAc 'select pg_is_in_recovery()')" = f ]; do sleep 2; done
   docker compose $F exec -T metadata psql -U rolloutlab -d rolloutlab -c 'ALTER SYSTEM RESET recovery_target_time' -c 'ALTER SYSTEM RESET recovery_target_action'
   ```

   After promotion the server continues on a new timeline and keeps archiving to the same bucket.

4. Start RolloutLab, take a fresh base backup and verify:

   ```sh
   docker compose $F up -d rolloutlab
   ../../scripts/ops/pitr-basebackup.sh
   docker compose $F exec rolloutlab rolloutlab db status
   ```

   Then `rolloutlab inspect` a recent bundle (`trusted: true`) as in the restore procedure in
   [Operations](../guides/operations.md#backup-and-restore-procedure). Campaigns that were running at
   the target time are re-queued by lease expiry and re-run; their partial lab results are not trusted.
