#!/usr/bin/env bash
# Cross-compile the release Go binaries (RL-FR-36): rolloutlab for every release target, and the lab
# delay proxy for Linux (it runs inside Linux lab containers). Static (CGO off), trimmed paths.
# Usage: build-go.sh VERSION OUTDIR   ->  OUTDIR/<os>_<arch>/rolloutlab[.exe], rolloutlab-labproxy
set -euo pipefail
VERSION="${1:?version}"
OUT="${2:?output dir}"
case "$VERSION" in *[!0-9A-Za-z.-]*) echo "invalid version: $VERSION" >&2; exit 2 ;; esac
cd "$(dirname "$0")/../.."
export CGO_ENABLED=0
LDFLAGS="-s -w -buildid= -X github.com/rolloutlab/rolloutlab/internal/boot.Version=$VERSION"
for target in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64; do
  os="${target%_*}" arch="${target#*_}" exe=""
  [ "$os" = windows ] && exe=".exe"
  mkdir -p "$OUT/$target"
  GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false -ldflags "$LDFLAGS" -o "$OUT/$target/rolloutlab$exe" ./cmd/rolloutlab
  if [ "$os" = linux ]; then
    GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o "$OUT/$target/rolloutlab-labproxy" ./cmd/labproxy
  fi
  echo "built $target"
done
