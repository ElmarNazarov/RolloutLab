#!/usr/bin/env bash
# Licence audit and third-party notices (RL-NFR-19, technical specification 17.4). Every collector runs
# in a container pinned by digest with an exactly pinned tool version, so CI and a workstation produce
# the same THIRD_PARTY_NOTICES.md:
#   Go      go-licenses v2.0.1 over ./cmd/... for linux, darwin and windows (the shipped binaries)
#   Rust    cargo-deny 0.22.3 `check` with deny.toml (licences, bans, advisories, sources) + cargo metadata
#   npm     the lockfiles (apps/web, sdk/typescript); only production packages are judged
#   Python  pip-licenses 5.5.0 over a venv with the runtime dependencies of ai/ and sdk/python
# then scripts/ci/licenses.py judges every licence and writes (--write) or checks (--check, default)
# THIRD_PARTY_NOTICES.md. Needs only bash and Docker (with network access to the module proxies).
# Optional cache volumes: GOMOD_VOLUME, GOCACHE_VOLUME, CARGO_VOLUME (e.g. rl-gomod rl-gocache rl-cargo).
set -euo pipefail
mode="${1:---check}"
case "$mode" in --check|--write) ;; *) echo "usage: $0 [--check|--write]" >&2; exit 2 ;; esac
ROOT="$(cd "$(dirname "$0")/../.." && (pwd -W 2>/dev/null || pwd))"
export MSYS_NO_PATHCONV=1
GO_IMAGE="${GO_IMAGE:-golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e}"
RUST_IMAGE="${RUST_IMAGE:-rust:1.100.1-bookworm@sha256:ee8a3230f0354f37138a93947f3e75893448215e160623e125340aa2da114b1d}"
PY_IMAGE="${PY_IMAGE:-python:3.13.18-slim-bookworm@sha256:e7eb637a371cde6969075753238611dfda78dc9eeea4b5790708ebf4f1addee7}"
out=target/licenses   # inside the repository (ignored by git), so every container sees it at /src
mkdir -p "$ROOT/$out"

go_cache=()
[ -n "${GOMOD_VOLUME:-}" ] && go_cache+=(-v "$GOMOD_VOLUME:/go/pkg/mod")
[ -n "${GOCACHE_VOLUME:-}" ] && go_cache+=(-v "$GOCACHE_VOLUME:/root/.cache/go-build")
cargo_cache=()
[ -n "${CARGO_VOLUME:-}" ] && cargo_cache+=(-v "$CARGO_VOLUME:/usr/local/cargo/registry")

echo "licenses: Go modules (go-licenses v2.0.1)"
docker run --rm "${go_cache[@]}" -v "$ROOT:/src" -w /src -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 -e OUT="$out" "$GO_IMAGE" sh -euc '
  GOBIN=/tmp/bin go install github.com/google/go-licenses/v2@v2.0.1
  for os in linux darwin windows; do
    GOOS=$os go list -deps -f "{{with .Module}}{{.Path}} {{.Version}}{{end}}" ./cmd/... | sort -u > "$OUT/go-modules-$os.txt"
    GOOS=$os /tmp/bin/go-licenses report ./cmd/... --ignore github.com/rolloutlab/rolloutlab \
      --template scripts/ci/go-licenses.tpl > "$OUT/go-report-$os.csv" 2> "$OUT/go-report-$os.log" \
      || { tail -20 "$OUT/go-report-$os.log" >&2; exit 1; }
  done'

echo "licenses: Rust crates (cargo-deny 0.22.3)"
docker run --rm "${cargo_cache[@]}" -v "$ROOT:/src" -w /src -e OUT="$out" "$RUST_IMAGE" sh -euc '
  cargo install cargo-deny --locked --version 0.22.3 --root /tmp/deny -q
  /tmp/deny/bin/cargo-deny --locked check
  cargo metadata --locked --format-version 1 > "$OUT/cargo-metadata.json"'

echo "licenses: Python runtime dependencies (pip-licenses 5.5.0)"
docker run --rm -v "$ROOT:/src" -w /src -e OUT="$out" -e PIP_DISABLE_PIP_VERSION_CHECK=1 -e PIP_ROOT_USER_ACTION=ignore "$PY_IMAGE" sh -euc '
  pip install -q pip-licenses==5.5.0
  python -m venv /tmp/v
  cp -r ai sdk/python /tmp/   # build outside the bind mount: no egg-info or build/ in the tree
  /tmp/v/bin/pip install -q /tmp/ai /tmp/python
  pip-licenses --python /tmp/v/bin/python --from mixed --format json > "$OUT/python.json"'

echo "licenses: judge and notices"
docker run --rm -v "$ROOT:/src" -w /src "$PY_IMAGE" python3 scripts/ci/licenses.py \
  --go-report "$out/go-report-linux.csv" --go-modules "$out/go-modules-linux.txt" \
  --go-report "$out/go-report-darwin.csv" --go-modules "$out/go-modules-darwin.txt" \
  --go-report "$out/go-report-windows.csv" --go-modules "$out/go-modules-windows.txt" \
  --cargo-metadata "$out/cargo-metadata.json" \
  --npm apps/web/package-lock.json --npm sdk/typescript/package-lock.json \
  --python "$out/python.json" \
  "$mode" THIRD_PARTY_NOTICES.md
