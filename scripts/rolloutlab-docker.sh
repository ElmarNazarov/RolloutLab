#!/usr/bin/env bash
# Run the rolloutlab CLI inside its container so the lab worker can join the internal lab
# networks (boot.ErrLabOutsideContainer points here; RL-FR-11, RL-NFR-20).
#
#   scripts/rolloutlab-docker.sh doctor --require-lab
#   scripts/rolloutlab-docker.sh rehearse --dir wh --spec release.yaml --approve
#
# The current directory is mounted at /work (it must be writable by uid 10001 for init/pin) and
# is the working directory; state lives in the
# named volume rolloutlab-home. Mounting the Docker socket is root-equivalent: use this only on
# your own machine with your own repositories. Build the image first (`just images`).
set -euo pipefail
image="${ROLLOUTLAB_IMAGE:-rolloutlab/rolloutlab:dev}"
sock="${DOCKER_SOCK:-/var/run/docker.sock}"
if [ -z "${DOCKER_GID:-}" ]; then
  DOCKER_GID="$(docker run --rm --entrypoint stat -v "$sock:/var/run/docker.sock" "$image" -c %g /var/run/docker.sock 2>/dev/null || echo 0)"
fi
tty=()
[ -t 0 ] && [ -t 1 ] && tty=(-it)
# ${tty[@]+...}: an empty array under set -u aborts on bash < 4.4 (macOS /bin/bash 3.2).
exec docker run --rm ${tty[@]+"${tty[@]}"} --group-add "$DOCKER_GID" \
  -v "$sock:/var/run/docker.sock" -v rolloutlab-home:/var/lib/rolloutlab -v "$PWD:/work" -w /work \
  --security-opt no-new-privileges:true --cap-drop ALL \
  "$image" "$@"
