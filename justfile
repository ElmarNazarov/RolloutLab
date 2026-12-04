# RolloutLab task runner. Native toolchains: Go 1.27, Rust 1.100, Python 3.13, Node 22, Docker.
# Hosts without native toolchains can run Go/Rust through the pinned containers in scripts/dev/
# (e.g. `scripts/dev/go.sh go test ./...`).

set shell := ["bash", "-euo", "pipefail", "-c"]

planner := justfile_directory() / "bin/rolloutlab-planner"

default:
    @just --list

# Build the planner, the Go binaries and the web UI.
build: build-planner
    go build -trimpath -o bin/ ./cmd/...
    cd apps/web && npm ci --no-audit --no-fund && npm run build

build-planner:
    cargo build --release --locked -p rolloutlab-planner
    mkdir -p bin && cp target/release/rolloutlab-planner bin/

# Unit, property and contract tests (no Docker needed).
test: test-rust test-go test-python test-ts

test-rust:
    cargo test --workspace --locked

test-go: build-planner
    ROLLOUTLAB_PLANNER={{planner}} go test ./...

test-python:
    cd ai && pip install -q -e ".[dev]" && python -m pytest -q
    cd sdk/python && pip install -q -e ".[dev]" && python -m pytest -q

test-ts:
    cd sdk/typescript && npm ci --no-audit --no-fund && npx vitest run
    cd apps/web && npm ci --no-audit --no-fund && npx vitest run

# Lab tests against the local Docker engine (isolated internal networks, no egress).
test-lab: build-planner example-images
    ROLLOUTLAB_PLANNER={{planner}} ROLLOUTLAB_TEST_DOCKER=1 go test -count=1 ./internal/lab/ ./internal/rehearsal/ ./internal/campaign/

example-images:
    docker build -q -t rolloutlab-example/warehouse-api:v1 examples/warehouse/app/v1
    docker build -q -t rolloutlab-example/warehouse-api:v2 examples/warehouse/app/v2

lint:
    cargo fmt --all --check
    cargo clippy --workspace --all-targets --locked -- -D warnings
    test -z "$(gofmt -l cmd internal schemas examples)"
    go vet ./...
    cd ai && ruff format --check && ruff check && mypy src
    cd sdk/python && ruff format --check && ruff check && mypy src
    cd sdk/typescript && npx tsc --noEmit
    cd apps/web && npx tsc --noEmit

# Requirements <-> traceability <-> repository consistency (SD-02, SD-07).
spec-check:
    python3 scripts/spec/check.py

spec-extract:
    python3 scripts/spec/extract_requirements.py

# RolloutBench model-level suite; writes benchmarks/results/.
bench:
    cargo run -q --release --locked -p rolloutlab-planner --bin rolloutbench > benchmarks/results/rolloutbench-model-v0.json

bench-nfr02:
    cargo test --release --locked -p rolloutlab-planner --test nfr02_bench -- --ignored --nocapture

images:
    docker build -f deploy/docker/Dockerfile -t rolloutlab/rolloutlab:dev .
    docker build -t rolloutlab/web:dev apps/web

compose-up:
    scripts/compose-init.sh

helm-lint:
    helm lint deploy/helm/rolloutlab

# Security and licence audits of pinned dependencies.
audit:
    govulncheck ./...
    cargo audit
    cd ai && pip-audit
    cd apps/web && npm audit --omit=dev
