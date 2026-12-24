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

# RL-NFR-17: branch coverage of every language against scripts/ci/branch-coverage-thresholds.txt
# (Go: gobco, Rust: cargo-llvm-cov --branch on the pinned nightly, Python: coverage.py --branch,
# TypeScript: @vitest/coverage-v8). Go needs ROLLOUTLAB_TEST_PG_DSN for the PostgreSQL-backed tests.
coverage-branch: build-planner
    ROLLOUTLAB_PLANNER={{planner}} bash scripts/ci/branch-coverage.sh go
    rustup toolchain install nightly-2026-12-15 --profile minimal --component llvm-tools-preview
    bash scripts/ci/branch-coverage.sh rust
    pip install -q coverage==7.18.0
    bash scripts/ci/branch-coverage.sh python ai
    bash scripts/ci/branch-coverage.sh python sdk/python
    bash scripts/ci/branch-coverage.sh ts sdk/typescript
    bash scripts/ci/branch-coverage.sh ts apps/web

# Lab tests against the local Docker engine (isolated internal networks, no egress). Lab workers
# must share the internal lab network, so the tests run inside a container, exactly as in CI
# (.github/workflows/ci.yml); on the host they could not reach lab services (RL-FR-11, SD-12).
# The tests run in a Linux container, so the planner is built in the Rust container as a Linux
# binary (bin/linux/), whatever the host OS; the host build in bin/ is left untouched.
test-lab: example-images
    RUST_IMAGE="${RUST_IMAGE:-rust:1.100.1-bookworm}" scripts/dev/build-planner.sh bin/linux/rolloutlab-planner
    docker run --rm -v /var/run/docker.sock:/var/run/docker.sock -v "{{justfile_directory()}}:/src" -w /src \
      -v rl-gomod:/go/pkg/mod -v rl-gocache:/root/.cache/go-build \
      -e ROLLOUTLAB_PLANNER=/src/bin/linux/rolloutlab-planner -e ROLLOUTLAB_LABPROXY=/src/bin/linux/rolloutlab-labproxy \
      -e ROLLOUTLAB_TEST_DOCKER=1 -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
      golang:1.27.5-bookworm sh -c "go build -trimpath -o bin/linux/rolloutlab-labproxy ./cmd/labproxy && go test -count=1 ./internal/lab/ ./internal/rehearsal/ ./internal/campaign/"

# Database matrix lab tests (RL-NFR-16, RL-FR-13): PostgreSQL 16 and 17, MySQL 8.4 and the Flyway
# and Alembic runners, inside a container exactly as test-lab.
test-lab-db:
    docker pull -q postgres:16.10-bookworm
    docker pull -q postgres:17.6-bookworm
    docker pull -q mysql:8.4.6
    docker pull -q flyway/flyway:11.14.1
    docker build -q -t rolloutlab/alembic-runner:dev deploy/runners/alembic
    docker run --rm -v /var/run/docker.sock:/var/run/docker.sock -v "{{justfile_directory()}}:/src" -w /src \
      -v rl-gomod:/go/pkg/mod -v rl-gocache:/root/.cache/go-build \
      -e ROLLOUTLAB_TEST_DOCKER=1 -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
      golang:1.27.5-bookworm go test -count=1 -v -run 'TestDocker(PostgresMatrix|MySQLLab|FlywayRunner|AlembicRunner)' ./internal/lab/

# Images the warehouse example declares; `rolloutlab release pin` needs all of them locally.
example-images:
    docker build -q -t rolloutlab-example/warehouse-api:v1 examples/warehouse/app/v1
    docker build -q -t rolloutlab-example/warehouse-api:v2 examples/warehouse/app/v2
    for v in v1 v2 v2-compatible; do docker build -q --build-arg VERSION=$v -t rolloutlab-example/grpc-orders:$v examples/grpc-contracts/app; done
    docker pull -q postgres:17.6-bookworm

# Images of the Go net/http (with RabbitMQ and Kafka workers) and NestJS (API and RabbitMQ worker)
# reference projects (RL-FR-12, RL-FR-16).
reference-images:
    docker build -q -t rolloutlab-example/warehouse-go-api:v1 examples/warehouse-go/app/v1
    docker build -q -t rolloutlab-example/warehouse-go-api:v2 examples/warehouse-go/app/v2
    docker build -q -t rolloutlab-example/warehouse-go-worker:v1 examples/warehouse-go/worker/v1
    docker build -q -t rolloutlab-example/warehouse-go-worker:v2 examples/warehouse-go/worker/v2
    docker build -q -t rolloutlab-example/warehouse-go-kafka-worker:v1 examples/warehouse-go-kafka/worker/v1
    docker build -q -t rolloutlab-example/warehouse-go-kafka-worker:v2 examples/warehouse-go-kafka/worker/v2
    docker build -q -t rolloutlab-example/warehouse-nestjs-api:v1 examples/warehouse-nestjs/app/v1
    docker build -q -t rolloutlab-example/warehouse-nestjs-api:v2 examples/warehouse-nestjs/app/v2
    docker build -q -t rolloutlab-example/warehouse-nestjs-worker:v1 examples/warehouse-nestjs-worker/worker/v1
    docker build -q -t rolloutlab-example/warehouse-nestjs-worker:v2 examples/warehouse-nestjs-worker/worker/v2
    docker pull -q postgres:17.6-bookworm
    docker pull -q rabbitmq:4.0-alpine
    docker pull -q apache/kafka:3.9.0

lint:
    cargo fmt --all --check
    cargo clippy --workspace --all-targets --locked -- -D warnings
    test -z "$(gofmt -l cmd internal schemas examples)"
    go vet ./...
    cd ai && ruff format --check && ruff check && mypy src
    cd sdk/python && ruff format --check && ruff check && mypy src
    cd sdk/typescript && npx tsc --noEmit
    cd apps/web && npx tsc --noEmit

# Hash-pinned Python dependencies of the spec gate (jsonschema for Draft 2020-12 validation, SD-07).
spec-deps:
    python3 -m pip install -q --require-hashes -r scripts/spec/requirements.txt

# Spec gate image with the same pinned dependencies, for hosts without Python (CONTRIBUTING.md).
spec-image:
    docker build -q -t rl-spec:local -f scripts/spec/Dockerfile scripts/spec

# Requirements/traceability/repository consistency, lifecycle and links, Draft 2020-12 schema
# validation, approval records and unapproved changes, stale evidence (SD-02, SD-07, SD-12);
# feature folders specs/NNN-*/ complete and linked to traceability (SD-03). The freshness of the
# requirement index against the internal Master needs RL_INTERNAL_DIR (default .internal); without
# it that one check prints SKIPPED, everything else runs.
spec-check:
    python3 -m unittest -q scripts/spec/test_check.py
    python3 scripts/spec/check.py
    python3 -m unittest -q scripts/spec/test_check_features.py
    python3 scripts/spec/check_features.py

# Regenerate docs/reference/{cli,api,config,exit-codes}.md from the code (RL-NFR-20). CI fails when
# they are not current (internal/docgen TestReferenceIsCurrent and `go run ./internal/docgen/gen -check`).
docs-reference:
    go run ./internal/docgen/gen

# Requirement -> status, tests, gaps, features, tasks, PRs, releases (SD-02, SD-12).
spec-trace:
    python3 scripts/spec/check.py --trace

# JSON Schema contracts only: full Draft 2020-12 meta validation, unique $id, resolvable $ref.
spec-contract-check:
    python3 scripts/spec/check.py --contracts

# Release gate (SD-09): all checks, and fails while any requirement is not accepted, the
# constitution, the Master or a proposed RFC awaits the owner's decision, or the internal
# specification (RL_INTERNAL_DIR, default .internal) is not available.
spec-release-check:
    python3 scripts/spec/check.py --release

# Link requirements to feature folders and tasks, and to merged PRs and release tags; commit the result.
spec-backfill:
    python3 scripts/spec/backfill_features.py
    python3 scripts/spec/backfill_prs.py

# Re-extract requirements.yaml in the internal clone (RL_INTERNAL_DIR, default .internal: a clone of
# the private ElmarNazarov/RolloutLab-internal) and the public specs/revision-manifest.json from the
# internal Master, constitution and RFCs. Commit each file in its own repository.
spec-extract:
    python3 scripts/spec/extract_requirements.py

# RolloutBench model-level suite; writes benchmarks/results/.
bench:
    cargo run -q --release --locked -p rolloutlab-planner --bin rolloutbench > benchmarks/results/rolloutbench-model-v0.json

# RolloutBench lab level (needs the Docker socket): builds and pulls the images, lints each
# PostgreSQL case with squawk, runs every lab campaign plus replays; resumable, writes
# benchmarks/results/lab/ (benchmarks/lab/README.md). Harness flags pass through, e.g.
# `just bench-lab -mode dev -case ctl-safe-order/pg17-py`.
bench-lab *ARGS:
    bash scripts/bench/lab.sh {{ARGS}}

# NFR-02 planner p95; writes benchmarks/results/nfr02-planner-p95.json (override with
# ROLLOUTLAB_NFR02_OUT; label the host with ROLLOUTLAB_NFR02_HOST).
bench-nfr02:
    ROLLOUTLAB_NFR02_OUT="${ROLLOUTLAB_NFR02_OUT:-{{justfile_directory()}}/benchmarks/results/nfr02-planner-p95.json}" \
        cargo test --release --locked -p rolloutlab-planner --test nfr02_bench -- --ignored --nocapture

# Reference-host series for RL-NFR-02 and RL-NFR-04 (8-CPU pinned; the lab part needs Docker).
bench-reference-host mode="all":
    scripts/bench/reference-host.sh {{mode}}

images:
    docker build -f deploy/docker/Dockerfile -t rolloutlab/rolloutlab:dev .
    docker build -t rolloutlab/web:dev apps/web

compose-smoke:
    bash scripts/compose-smoke.sh

compose-up:
    scripts/compose-init.sh

helm-lint:
    helm lint deploy/helm/rolloutlab

# Security and licence audits of pinned dependencies.
audit: licenses secret-scan
    govulncheck ./...
    cargo audit
    cd ai && pip-audit
    cd apps/web && npm audit --omit=dev

# Licence audit (Go, Rust via cargo-deny and deny.toml, npm, Python) in pinned containers; fails on a
# disallowed licence or a stale THIRD_PARTY_NOTICES.md. `just licenses --write` regenerates it.
licenses mode="--check":
    bash scripts/ci/licenses.sh {{mode}}

# gitleaks v8.30.1 over the full git history (redacted output; allowlists in .gitleaks.toml).
secret-scan:
    docker run --rm -v "{{justfile_directory()}}:/repo" -w /repo -e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0=/repo \
      ghcr.io/gitleaks/gitleaks:v8.30.1@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f git --config /repo/.gitleaks.toml --redact --no-banner --exit-code 1 /repo

# Helm chart assertions: pod disruption budgets, topology spread, graceful shutdown, load shedding.
helm-test:
    bash scripts/ci/helm-render.sh target/helm
    RENDER_DIR=target/helm python3 -m unittest -v scripts/ci/test_helm_chart.py
