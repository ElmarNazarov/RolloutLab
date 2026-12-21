#!/usr/bin/env bash
# Runs the nearest analogs on the upstream migrations of the RolloutBench OSS scenarios
# (benchmarks/oss/README.md, "Comparison"): squawk, eugene lint, atlas migrate lint and pgroll convert, each from
# its official release image pinned by digest. Raw outputs go to <out> (default
# benchmarks/results/oss-comparison/raw); benchmarks/results/oss-comparison.json is written by hand
# from them. Needs Docker (no socket is mounted into any container); no upstream code runs.
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
root="$(cd "$here/../.." && pwd)"
out="${1:-$root/benchmarks/results/oss-comparison/raw}"
SQUAWK="ghcr.io/sbdchd/squawk:2.75.0@sha256:5c1fddeee26b652888ab773080539962ee39376a40b427be50109d973d167261"
EUGENE="ghcr.io/kaaveland/eugene:0.8.5@sha256:c6b0780292fdadeb1257d642aeb0167776b8834db1b7bfb013011f02adab5e90"
PGROLL="ghcr.io/xataio/pgroll:v0.16.3@sha256:aca5425285691ed78079196c1629de039e7d7b795773b1ff63e1419d79dbd830"
host() { (cd "$1" && pwd -W 2>/dev/null || pwd); }
export MSYS_NO_PATHCONV=1

in="$(mktemp -d)"
trap 'rm -rf "$in"' EXIT
strip() { cat "$@" | grep -v '^-- rolloutlab'; }
# The upstream change exactly as upstream runs it (one file), and the old schema it applies to.
mkdir -p "$in/umami-visit-id" "$in/miniflux-api-key-hash" "$in/supabase-auth-identity-pk"
cp "$here/umami-visit-id/_upstream/new/db/postgresql/migrations/05_add_visit_id/migration.sql" "$in/umami-visit-id/change.sql"
strip "$here"/miniflux-api-key-hash/migrations/0[1-4]_*.sql > "$in/miniflux-api-key-hash/change.sql"
strip "$here/supabase-auth-identity-pk/migrations/20231117164230_add_id_pkey_identities.sql" > "$in/supabase-auth-identity-pk/change.sql"
for s in umami-visit-id miniflux-api-key-hash supabase-auth-identity-pk; do
  strip "$here/$s/db/baseline.sql" > "$in/$s/schema.sql"
done
mkdir -p "$out"

for s in umami-visit-id miniflux-api-key-hash supabase-auth-identity-pk; do
  # squawk: static lint of the change file, PostgreSQL 17, migrations wrapped in a transaction.
  docker run --rm -v "$(host "$in"):/data:ro" "$SQUAWK" --pg-version 17 --assume-in-transaction \
    --reporter gcc "/data/$s/change.sql" > "$out/squawk-$s.txt" 2>&1 || echo "exit $?" >> "$out/squawk-$s.txt"
  # eugene: static lint (syntax tree) of the same change file.
  docker run --rm -v "$(host "$in"):/data:ro" "$EUGENE" lint "/data/$s/change.sql" > "$out/eugene-$s.txt" 2>&1 || echo "exit $?" >> "$out/eugene-$s.txt"
  # pgroll: which statements become versioned (backward-compatible) operations.
  docker run --rm -v "$(host "$in"):/data:ro" "$PGROLL" convert "/data/$s/change.sql" > "$out/pgroll-$s.txt" 2>&1 || echo "exit $?" >> "$out/pgroll-$s.txt"
done

# atlas: migrate lint of the change on top of the old schema, against a dev PostgreSQL 17.
docker build -q -t rolloutlab-oss/atlas-pg:1.4.0 -f "$(host "$here/comparison")/atlas-pg.Dockerfile" "$(host "$here/comparison")" >/dev/null
docker run --rm -v "$(host "$in"):/in:ro" -v "$(host "$here/comparison"):/c:ro" rolloutlab-oss/atlas-pg:1.4.0 bash /c/atlas-lint.sh > "$out/atlas.txt" 2>&1 || true
echo "raw outputs in $out"
