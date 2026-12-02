#!/usr/bin/env bash
# Generate local compose secrets and start the reference install.
set -euo pipefail
cd "$(dirname "$0")/../deploy/compose"
mkdir -p secrets registries
if [ ! -s secrets/metadata_password ]; then
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' > secrets/metadata_password
fi
printf 'postgresql://rolloutlab:%s@metadata:5432/rolloutlab?sslmode=disable' "$(cat secrets/metadata_password)" > secrets/metadata_dsn
chmod 600 secrets/metadata_password secrets/metadata_dsn
docker compose up -d --build
echo "API:  http://127.0.0.1:8480  (bootstrap token: docker compose exec rolloutlab cat /var/lib/rolloutlab/bootstrap-token)"
echo "Web:  http://127.0.0.1:3000"
