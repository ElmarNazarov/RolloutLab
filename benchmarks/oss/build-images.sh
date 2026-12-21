#!/usr/bin/env bash
# Build the harness images of the RolloutBench OSS scenarios (rolloutlab-oss/<scenario>:old|new).
# Each image serves the statements of one upstream revision (app/<rev>/main.go); no upstream code
# is built or run. Usage: benchmarks/oss/build-images.sh [scenario ...]
set -euo pipefail
cd "$(dirname "$0")"
scenarios=("$@")
[ ${#scenarios[@]} -gt 0 ] || scenarios=(umami-visit-id miniflux-api-key-hash supabase-auth-identity-pk)
for s in "${scenarios[@]}"; do
  for rev in old new; do
    docker build -q -f harness/Dockerfile --build-arg "APP=$s/app/$rev" -t "rolloutlab-oss/$s:$rev" .
  done
done
