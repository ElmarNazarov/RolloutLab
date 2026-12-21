#!/bin/bash
# Runs inside rolloutlab-oss/atlas-pg: lints /in/<scenario>/change.sql on top of schema.sql.
set -u
export POSTGRES_PASSWORD=lab-only
docker-entrypoint.sh postgres >/tmp/pg.log 2>&1 &
for _ in $(seq 60); do pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1 && break; sleep 1; done
sleep 2
for d in /in/*/; do
  s="$(basename "$d")"
  m="/tmp/m/$s"; mkdir -p "$m"
  cp "$d/schema.sql" "$m/1_baseline.sql"; cp "$d/change.sql" "$m/2_change.sql"
  PGPASSWORD=lab-only psql -q -h 127.0.0.1 -U postgres -c "CREATE DATABASE \"dev_$s\"" >/dev/null
  atlas migrate hash --dir "file://$m" >/dev/null 2>&1
  echo "### $s"
  atlas migrate lint --dir "file://$m" --dev-url "postgres://postgres:lab-only@127.0.0.1:5432/dev_$s?sslmode=disable" --latest 1 2>&1
  echo "### exit $?"
done
