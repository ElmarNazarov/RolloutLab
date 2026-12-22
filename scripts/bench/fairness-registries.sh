#!/usr/bin/env bash
# RL-NFR-08: write one registry per fairness project, a copy of examples/warehouse whose registry id
# and release project are the project id (a registry declares exactly one project).
# Usage: fairness-registries.sh <out dir> <projects>   (projects: number of fair-p* projects, default 4;
# fair-noisy is always added). Existing copies of these projects in <out dir> are replaced.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OUT="${1:?usage: fairness-registries.sh <out dir> [projects]}"
N="${2:-4}"
case "$N" in '' | *[!0-9]*) echo "fairness-registries: projects must be a number" >&2; exit 2 ;; esac
mkdir -p "$OUT"
names=()
for i in $(seq 0 $((N - 1))); do names+=("fair-p$i"); done
names+=(fair-noisy)
for p in "${names[@]}"; do
  rm -rf "${OUT:?}/$p"
  cp -R "$ROOT/examples/warehouse" "$OUT/$p"
  for f in rolloutlab.yaml release.yaml release-negative-nulls.yaml; do
    sed -e "s/^id: demo-order$/id: $p/" -e "s/^project: demo-order$/project: $p/" "$ROOT/examples/warehouse/$f" >"$OUT/$p/$f"
  done
  grep -q "^id: $p$" "$OUT/$p/rolloutlab.yaml" || { echo "fairness-registries: could not set the registry id of $p" >&2; exit 1; }
  chmod -R a+rX "$OUT/$p"
done
echo "${names[@]}"
