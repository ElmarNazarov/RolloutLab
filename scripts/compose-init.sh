#!/usr/bin/env bash
# Generate local compose secrets and start the reference install (RL-NFR-20, RL-FR-11).
#   scripts/compose-init.sh          personal profile (compose.yaml)
#   scripts/compose-init.sh --team   team profile: + S3-compatible CAS and WAL archiving (compose.team.yaml, RL-NFR-11)
set -euo pipefail
cd "$(dirname "$0")/../deploy/compose"
files=(-f compose.yaml)
team=""
case "${1:-}" in
  --team) team=1; files+=(-f compose.team.yaml) ;;
  "") ;;
  *) echo "usage: scripts/compose-init.sh [--team]" >&2; exit 2 ;;
esac
umask 077
mkdir -p secrets registries
# The secrets directory stays private to the host user (0700). The files themselves are 0644
# because Compose bind-mounts them with host permissions and the containers run as other uids
# (rolloutlab uid 10001, postgres uid 999); 0600 would make them unreadable inside.
chmod 700 secrets
if [ ! -s secrets/metadata_password ]; then
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' > secrets/metadata_password
fi
printf 'postgresql://rolloutlab:%s@metadata:5432/rolloutlab?sslmode=disable' "$(cat secrets/metadata_password)" > secrets/metadata_dsn
chmod 644 secrets/metadata_password secrets/metadata_dsn
if [ -n "$team" ]; then
  [ -s secrets/cas_access_key ] || printf 'rolloutlab-%s' "$(head -c 6 /dev/urandom | od -An -tx1 | tr -d ' \n')" > secrets/cas_access_key
  [ -s secrets/cas_secret_key ] || head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' > secrets/cas_secret_key
  chmod 644 secrets/cas_access_key secrets/cas_secret_key
fi

# The worker runs as uid 10001 and needs the group that owns the Docker socket *as seen inside a
# container* (Linux: usually the host `docker` group; Docker Desktop: 0). Without it every
# campaign degrades to MODEL_ONLY. An explicit DOCKER_GID in the environment wins.
if [ -z "${DOCKER_GID:-}" ]; then
  docker pull -q postgres:17.6-bookworm >/dev/null
  # MSYS_NO_PATHCONV: Git Bash on Windows would rewrite the socket path and %g otherwise.
  DOCKER_GID="$(MSYS_NO_PATHCONV=1 docker run --rm --entrypoint stat -v /var/run/docker.sock:/var/run/docker.sock \
    postgres:17.6-bookworm -c %g /var/run/docker.sock 2>/dev/null || true)"
  if [ -z "$DOCKER_GID" ]; then
    DOCKER_GID="$(stat -c %g /var/run/docker.sock 2>/dev/null || stat -f %g /var/run/docker.sock)"
  fi
fi
export DOCKER_GID
echo "Docker socket group inside containers: $DOCKER_GID"

docker compose "${files[@]}" up -d --build
# Wait for the API/worker container to be running and serving before checking the lab, so a slow
# start is not misreported as a Docker socket group problem. The body goes to the shell's /dev/null:
# with MSYS_NO_PATHCONV=1 (Git Bash on Windows) `curl -o /dev/null` cannot write and always fails.
ready=""
for _ in $(seq 1 60); do
  if [ -n "$(docker compose "${files[@]}" ps --status running -q rolloutlab 2>/dev/null)" ] &&
    { ! command -v curl >/dev/null || curl -fsS http://127.0.0.1:8480/healthz >/dev/null 2>&1; }; then
    ready=1
    break
  fi
  sleep 2
done
if [ -z "$ready" ]; then
  echo "rolloutlab: the API container did not become ready within 120s; see: docker compose logs rolloutlab" >&2
  docker compose "${files[@]}" ps rolloutlab >&2 || true
  exit 5
fi
# Fail loudly when the worker cannot reach the lab runtime instead of silently running model-only.
if ! docker compose "${files[@]}" exec -T rolloutlab rolloutlab doctor --require-lab; then
  echo "rolloutlab doctor: the lab runtime is not reachable from the worker (see the doctor output above; check DOCKER_GID, docs/guides/deployment.md)" >&2
  exit 5
fi
echo "API:  http://127.0.0.1:8480  (bootstrap token: docker compose exec rolloutlab cat /var/lib/rolloutlab/bootstrap-token)"
echo "Web:  http://127.0.0.1:3000"
