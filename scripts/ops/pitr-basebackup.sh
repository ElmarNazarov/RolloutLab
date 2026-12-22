#!/usr/bin/env bash
# Base backup of the team-profile metadata PostgreSQL into the WAL archive bucket (RL-NFR-11).
# Run it from cron (for example daily); WAL between base backups is archived continuously by
# archive_command. The backup is written to a file first so a failed pg_basebackup is never
# uploaded; rolloutlab-walarchive also refuses a tar without a complete data directory.
#   scripts/ops/pitr-basebackup.sh [label]
set -euo pipefail
cd "$(dirname "$0")/../../deploy/compose"
label="${1:-}"
docker compose -f compose.yaml -f compose.team.yaml exec -T -e LABEL="$label" metadata bash -c '
  set -euo pipefail
  dir="$(mktemp -d)"; trap "rm -rf \"$dir\"" EXIT
  pg_basebackup -U "$POSTGRES_USER" -D "$dir" -Ft -X none --checkpoint=fast
  rolloutlab-walarchive base-push ${LABEL:+"$LABEL"} < "$dir/base.tar"'
