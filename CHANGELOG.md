# Changelog

All notable changes are recorded here. The project follows semantic versioning from 1.0.

## [Unreleased]

### Changed
- README, install guide and quick start use the 0.1.2 release; traceability records the verified
  build provenance of the 0.1.2 archives (RL-FR-36) and the passing CI run of the mTLS lab-host test
  (RL-NFR-12).

### Fixed
- The release workflow refuses a tag that already has a published release before building
  anything: re-pushing the v0.1.0 and v0.1.1 tags after the history rewrite rebuilt and moved
  their image tags. The new manual `image-retag` workflow points a release's image tag back at
  the digest that release signed, after verifying the signature (RL-FR-36).
- Every GitHub Action in every workflow is pinned by full commit SHA (CI, kind e2e and the gate
  example used major-version tags); CI now checks the pins of all workflow files (RL-FR-36).

## [0.1.2] - 2026-12-24

The first release whose archives and `SHA256SUMS` carry GitHub build provenance attestations (SLSA,
`actions/attest-build-provenance`, verified with `gh attestation verify`) and ship
`THIRD_PARTY_NOTICES.md` (RL-FR-36). It also brings the team lab host without a Docker socket (mutual
TLS to a dedicated lab host engine), secrets from files with rotation of signing keys, webhook secrets
and service tokens, load shedding, a graceful SIGTERM drain, supply-chain CI (secret scan, licence
audit, SBOMs), generated reference documentation the SDD lifecycle statuses, request-body deadlines for load shedding and a public repository without the internal specification documents (RL-NFR-19,
RL-NFR-08, RL-NFR-12, RL-NFR-20, SD-09).

### Fixed
- Load shedding (RL-NFR-08): a client trickling its request body no longer holds an in-flight slot
  indefinitely (new `ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS`, default 120, Helm
  `loadShedding.requestBodyTimeoutSeconds`), and only real SSE streams are exempt from the limit,
  not the `?format=json` events request.
- SIGTERM now stops `serve`, `worker` and `mcp` gracefully like Ctrl-C: before, only an interrupt was
  handled, so a worker stopped by Kubernetes or Docker died at once and its campaign waited for lease
  expiry instead of being released and re-queued (RL-NFR-10). Compose waits 100 s before SIGKILL.
- The Rust workspace crates are marked `publish = false` (they ship only inside RolloutLab).

### Changed
- The internal specification documents (the technical specification, the requirement texts
  extracted from it, the constitution and Spec Kit templates, the RFCs and the rules for AI agents)
  moved to a private repository. The spec gate reads them from `.internal/` or `RL_INTERNAL_DIR`;
  without them it uses the public `specs/revision-manifest.json` (requirement IDs and document
  digests, no specification text) and reports the one check that needs the private text as
  `SKIPPED`, never as a pass. The release gate fails without them. The engineering rules moved to
  `CONTRIBUTING.md` (SD-07, SD-09, SD-11, SD-12).
- The spec gate no longer treats a new or changed test file below a harness directory as making
  that harness's recorded evidence stale (SD-07). The historical single-process fairness run is no
  longer cited as RL-NFR-08 evidence: the Compose and kind runs supersede it.
- The CI lab step sets `ROLLOUTLAB_TEST_REQUIRE_LABHOST=1`: `TestDockerLabHostMutualTLS` fails
  instead of skipping when the Docker engine or the dind image is missing, so the team-profile mTLS
  path cannot pass CI by being skipped (RL-NFR-12).
- Traceability uses the lifecycle statuses of the specification (§16.3): planned, specified, ready,
  implemented, verified, accepted, blocked (SD-09). 75 former `implemented` entries whose listed
  tests all run green in CI are `verified`; 13 whose tests include runs outside CI (drills, load
  and reference-host harnesses, MySQL client tests) stay `implemented`, as do the 9 former
  `partial` entries with their gaps; SD-01 and SD-08 are `blocked` on the owner. None is
  `accepted`. RL-FR-36 went back to `implemented` with #37: build provenance is not yet on any
  published release. `just spec-release-check` now requires every requirement accepted and the
  constitution and Master approved.
- The spec gate validates every JSON Schema against the full Draft 2020-12 meta-schema with
  jsonschema 4.26.0, hash-pinned in `scripts/spec/requirements.txt` and installed by CI and the new
  spec image (`scripts/spec/Dockerfile`); without the package the gate fails with an install
  instruction (SD-07).
- The README quick start runs the signed release image instead of building it; the quick start
  guide defines `rolloutlab` as a function around the release image, carries the campaign and
  candidate ids in variables instead of placeholders and passes `--approve` to `replay`.

### Added
- SDD feature folders (SD-03): every folder `specs/001-*` to `specs/017-*` has spec, decisions,
  plan, checklist, tasks and analyze; tasks are `T-NNN-MM` rows with requirement IDs, files, tests
  and the delivering PR. Folders 009 to 017 (reference-host bench, cluster lab nodes, team profile
  operations, observability and fairness, RFCs/SDK/audit, RolloutBench lab, release supply chain,
  coverage, IR determinism) are backfilled from the merged pull requests and say so.
- Local Spec Kit templates in `.specify/templates/` and ADR 0010 (Spec Kit folder conventions, no
  network tool in the pipeline).
- `scripts/spec/check_features.py` with unit tests, run by `just spec-check` and the CI `spec`
  job: six files per folder, unique well-formed task IDs, requirement IDs present in
  traceability.yaml, done tasks naming files and tests that exist, every folder indexed in
  `specs/README.md`.
- Reference documentation generated from the code (RL-NFR-20, RL-T-30): `docs/reference/cli.md`
  (cobra command tree), `api.md` (OpenAPI operations, parameters, status codes and problem types),
  `config.md` (every environment variable the code reads and every Helm value, with defaults) and
  `exit-codes.md` (exit codes, campaign, candidate and recovery verdicts, gate outcomes with the
  exit codes the policy computes), an index and a glossary. `just docs-reference` regenerates them;
  a test and a CI step fail when they are stale or when a variable, verdict or exit code has no
  documented meaning.
- `install-from-docs` runs the README quick start and the quick start guide end to end against the
  published release the install guide verified, and fails when the guides do not name the latest
  release. `scripts/ci/doc_steps.py` markers can assert a block's exit code and output
  (`<!-- ci:run exit=4 expect="MODEL_ONLY" -->`) without changing the commands readers see.
- Supply-chain CI workflow `.github/workflows/supply-chain.yml` (RL-NFR-19), every action pinned by
  commit SHA and every image by digest: **secret scan** with gitleaks v8.30.1 over the full history
  (redacted; `.gitleaks.toml` allowlists only two fake test fixtures, by file and rule); **licence
  audit** (`scripts/ci/licenses.sh`: go-licenses v2.0.1, cargo-deny 0.22.3 with `deny.toml` for
  licences, bans, advisories and sources, npm lockfiles, pip-licenses 5.5.0) failing on a licence
  outside the permissive allow list or a stale notices file; **SBOMs** with syft v1.58.0 of the source
  tree, the Python runtime dependencies and the built image, checked for their Go, Rust, npm and Python
  components and kept as workflow artifacts.
- `THIRD_PARTY_NOTICES.md` (Go modules, Rust crates, npm and Python packages with their licences),
  generated and checked in CI and shipped in every release archive (RL-FR-36).
- Release: SLSA build provenance for the archives and `SHA256SUMS` with
  `actions/attest-build-provenance` v4.2.2; `gh attestation verify` in
  `docs/guides/verify-release.md` (RL-FR-36).
- Load shedding beyond the per-project 429 (RL-NFR-08): a bound on concurrently served API requests
  (`ROLLOUTLAB_MAX_INFLIGHT_REQUESTS`, default 256) and a global backlog of queued campaigns
  (`ROLLOUTLAB_MAX_QUEUED_GLOBAL`, default 200), both answering 503 `RESOURCE_LIMIT` with
  `Retry-After` (`/healthz` and event streams exempt), counted in `rolloutlab_requests_shed_total`
  with the `RolloutLabRequestsShed` alert; Helm `loadShedding.*` and Compose variables.
- Helm cluster resilience (specification 17.4): PodDisruptionBudgets for workers and web above one
  replica, soft topology spread by hostname, preStop pause and grace periods (`gracefulShutdown.*`),
  `web.replicas`; rendered-manifest assertions in the new ci `helm-chart` job.
- Approval records (SD-07, SD-12): `docs/approvals/` with a Draft 2020-12 record schema and the
  owner's procedure. spec-check fails on an unapproved change (an approved constitution, Master,
  Accepted RFC or accepted entry whose digest no longer matches its latest record) and on an
  accepted entry or Accepted RFC without a record, and warns while the constitution, the Master
  and proposed RFCs await the owner. `check.py --digest SUBJECT` prints the revision to record.
  No record exists yet.
- Traceability links ID -> feature -> task -> test -> PR -> release (SD-02, SD-03): `features`,
  `tasks` (`T-NNN-XX`), `prs` and `releases` per entry, backfilled by
  `scripts/spec/backfill_features.py` and `scripts/spec/backfill_prs.py` (`just spec-backfill`)
  and validated by spec-check; `just spec-trace` prints them.
- spec-check rejects traceability values with an unterminated double quote (the RL-NFR-02 and
  RL-NFR-04 notes were missing theirs) (SD-07).
- Stale-evidence warnings for every evidence file named in traceability (benchmark results, drill
  and load reports) recorded before its producing script or harness last changed (SD-07).
- Bundle signing key ring (RL-FR-27): `rolloutlab keys list|rotate`; rotation retires the active
  key into `signing.retired` (public keys only) and creates a new one, and retired keys keep
  verifying the bundles they signed. `ROLLOUTLAB_SIGNING_KEY_FILE` loads a key mounted by a secret
  manager (never created; group read allowed, other read refused) and
  `ROLLOUTLAB_SIGNING_RETIRED_KEYS_FILE` the retired keys.
- Webhook secret rotation (RL-FR-28): secrets are read per delivery from `NAME_FILE` or `NAME`, and
  `NAME_PREVIOUS[_FILE]` stays valid until `NAME_PREVIOUS_UNTIL` (at most 30 days ahead).
- Service token rotation (RL-FR-01): `rolloutlab token rotate --project p <id> [--grace 1h]` and
  `POST /v1/projects/{p}/tokens/{principal}/rotate`; the old token is revoked at once or expires
  after a grace window of at most 7 days. The SDKs wrap it: Python
  `Client.rotate_service_token(principal_id, grace_seconds=0)` and TypeScript
  `rotateServiceToken(principalId, { graceSeconds })` (both refuse a grace outside 0 to 7 days
  before sending).
- Helm: `secrets.signingKey`, `secrets.webhooks` (with rotation) and `secrets.csi` values mount
  secrets as files; External Secrets Operator and CSI secret store examples under
  `deploy/helm/rolloutlab/examples/`; `docs/guides/secrets.md` lists every secret and its rotation.

### Security
- Team profile without a Docker socket (Master §17.3, RL-NFR-12, RL-NFR-20): `ROLLOUTLAB_PROFILE=team`
  makes `serve` and `worker` refuse a configured, default or merely mounted local Docker socket and
  runtime-plugin sockets (`UNSUPPORTED`, exit 4); labs run on a dedicated Linux lab host whose
  Docker Engine the worker reaches over `tcp://` with mutual TLS (`DOCKER_TLS_VERIFY`,
  `DOCKER_CERT_PATH` or `ROLLOUTLAB_LAB_TLS_{CA,CERT,KEY}_FILE`); rootless Docker supported.
  `doctor` reports the profile and the lab transport (rootless or rootful engine) and fails the
  transport check in the team profile. New `deploy/compose/compose.labhost.yaml` (control host, no
  socket) and `compose.labhost-worker.yaml` (lab host), `scripts/labhost/gen-certs.sh`,
  `docs/guides/lab-host.md`; threat model T16.
- Plain `tcp://` (or `http://`) Docker endpoints are refused in every profile: a remote engine
  needs mutual TLS. **Behaviour change**: a personal install that pointed `DOCKER_HOST` at an
  unauthenticated tcp port now has no lab until it uses the local socket or mTLS.
- Secrets (§17.3, threat model T17): `serve` no longer prints the bootstrap admin token, only the
  path of its 0600 file; the remote CLI reads its token from `--token-file` or
  `ROLLOUTLAB_TOKEN_FILE` (`--token` is deprecated because the process list shows it); the AI
  provider key can come from `ROLLOUTLAB_AI_API_KEY_FILE`.

## [0.1.1] - 2026-12-22

### Security
- Container image: the runtime stage moves from `debian:bookworm-slim` to
  `gcr.io/distroless/cc-debian13:debug-nonroot` pinned by digest (glibc, libgcc, OpenSSL, CA
  certificates, tzdata and a static busybox for the documented shell steps; no package manager),
  still running as uid 10001. trivy: 227 findings with 1 critical and 11 high on 0.1.0, 41 with no
  critical and 1 high (glibc, no Debian fix yet) on 0.1.1; none fixable (RL-NFR-19).
- Example applications: `github.com/rabbitmq/amqp091-go` 1.10.0 → 1.17.0 in the warehouse-go
  worker (3 critical, 7 high, 1 medium advisories); `golang.org/x/net` 0.60.0 → 0.65.0 in the gRPC
  orders example (2 high, 2 medium); NestJS 11.1.6 → 11.2.14 in the four NestJS example apps
  (multer 2.0.2, path-to-regexp 8.2.0, file-type 21.0.0 and @nestjs/core advisories);
  `examples/modules.tar.gz` regenerated. Lab fixtures only, not part of the product image.

### Added
- Reference-host series for RL-NFR-02 and RL-NFR-04 (`scripts/bench/reference-host.sh`): 8-CPU
  pinned planner p95 (cold and warm) and a 20-run cached lab setup median, with recorded hardware,
  raw samples in `benchmarks/results/reference-host.json` and a generated
  `docs/benchmarks/reference-host.md`: planner p95 0.337 s, cached lab setup median 3.4 s.
- Dedicated lab nodes for the Kubernetes lab (RL-FR-35, RL-NFR-12): Helm `worker.kube.labTolerations`,
  `requireDedicatedNodes` and `keepControlPlaneOffLabNodes`; every lab, delay proxy and migration
  runner pod carries the lab node selector and tolerations; with dedicated nodes required the worker
  refuses a lab without labelled and tainted lab nodes and any lab pod bound elsewhere (infrastructure
  error, never a pass); control-plane pods keep off lab nodes.
- Lost lab node handling (RL-T-29): short lost-node tolerations, exec watch, and a lab check that
  records lab pods lost to the infrastructure as `INFRA_ERROR`; `rolloutlab retry <campaign>` re-runs a
  failed or `INFRA_ERROR` campaign as a new attempt.
- Multi-node kind profile (control plane, dedicated lab node, general worker; node images pinned by
  digest) and kind-e2e steps for lab pod placement, refusals without the lab label or taint, a node
  loss drill with retry and a restore drill of the metadata database and state volume.
- Team profile: S3-compatible content-addressed store (`ROLLOUTLAB_CAS_S3_*`, minio-go), every read
  verified against its SHA-256; Compose overlay `compose.team.yaml` with MinIO pinned by digest
  (RL-NFR-20).
- Point-in-time recovery of the metadata PostgreSQL: `rolloutlab-walarchive` as archive and restore
  command with verified segments and base backups, `scripts/ops/pitr-basebackup.sh`, restore guide
  and `scripts/drills/pitr-drill.sh` (crash RPO 51.7 s, RTO 3.9 s; point-in-time restore verified)
  (RL-NFR-11).
- Digest-pinned metadata migrations (`migrations/SHA256SUMS`): start-up refuses modified, unknown or
  newer migrations; `rolloutlab db status` and `rolloutlab db downgrade`; upgrade and rollback guide
  (RL-NFR-20).
- Support policy with upstream end-of-life dates and security patch timelines (`docs/support-policy.md`).
- Install guide for the signed release and the `install-from-docs` CI job that runs it on a fresh
  runner (RL-NFR-20, RL-T-30).
- RFCs 0001–0005 (status Proposed) for the Master deviations (durable campaigns instead of Temporal,
  built-in finite solver instead of Z3, minimal web stack, operator without controller-runtime) and
  the SD-01 review packet for the §8.4 irreversibility rule and the §8.2 `enumerationIncomplete` gap;
  ADR 0009 (SD-01, SD-10).
- OpenAPI conformance tests in the Python and TypeScript SDKs: every operation covered or excluded
  with a reason, every SDK type checked against its schema (RL-FR-29, SD-04).
- Optional MCP App: read-only `view_evidence` tool and `ui://rolloutlab/evidence-viewer.html` (RL-FR-30).
- Security audit scope and internal review report; CI job `audit` (cargo audit, npm audit,
  pip-audit) (RL-NFR-19).
- Prometheus metrics on `serve`/`worker --metrics-listen`: queue depth, wait and oldest wait per
  project, running campaigns, admission refusals, finished states, budget exhaustion and use, lease
  acquisitions, expiries, steals and losses, poison campaigns, artifact integrity failures; model
  call and token-budget textfile metrics from `rolloutlab-ai suggest --metrics-file` (RL-NFR-08, §13).
- `deploy/observability`: pinned Prometheus and Grafana Compose profile, provisioned dashboard,
  alert rules with promtool unit tests in CI; Helm `metrics.*` toggles for metrics Services,
  ServiceMonitor and PrometheusRule.
- k6 fairness and overload script (`benchmarks/load/fairness.js`), `scripts/bench/fairness.sh` for
  the Compose install and a fairness step in the kind end-to-end run (RL-NFR-08).
- RL-NFR-08 fairness results on the Compose reference install (`benchmarks/results/fairness.json`)
  and on the kind cluster (`benchmarks/results/fairness-kind.json`): 20/20 campaigns completed, Jain's
  index 0.997 and 0.995 over the fair projects, 9 of 30 burst submissions refused with 429.

### Changed
- OpenAPI components document Gate, Summary, Approvable, MissingInput, Event and ServiceToken; the
  campaign result schema documents candidates, recovery, runs, coverage, gate and replay; stored
  results never serialize those arrays as null (RL-FR-29).
- Operator Role reduced to get/list on `rehearsalruns` and patch on their status (RL-FR-35).
- Workers claim campaigns fairly across projects (fewest running, least recently served, longest
  wait; FIFO inside a project) instead of in project-id order (RL-NFR-08).
- Submissions beyond a project's backlog limit (`ROLLOUTLAB_MAX_QUEUED_PER_PROJECT`, default 20) are
  refused with 429 `RESOURCE_LIMIT`, the queue status and `Retry-After` (RL-NFR-08).
- RolloutBench lab level v1 (RL-NFR-05, RL-NFR-06, RL-T-08, RL-T-23): `internal/benchlab`,
  `cmd/rolloutbench-lab` and `just bench-lab` (scripts/bench/lab.sh). 74 generated lab campaigns
  (32 unsafe, 27 alternative, 15 controls) over every certified lab runtime, store and broker; expected
  outcomes and a 24-case stratified holdout committed by SHA-256 in benchmarks/lab/manifest.json;
  squawk, PR-author and model-on (NOT_RUN) arms; replay from signed bundles; resumable per-case
  results; metrics for false TESTED_PASS, holdout alternatives and replay rate. Run on the 0.1.1 catalogue: 74/74 as
  expected, 0 false TESTED_PASS, holdout alternatives 9/9, replay identical 73/74.
- MySQL 8 reference project for the compose-mysql lab (benchmarks/lab/apps/warehouse-go-mysql).

### Fixed
- Inventory: a MySQL `AUTO_INCREMENT` key counts as database-generated, like a serial or identity
  column, so writers that omit it are no longer reported incompatible with its NOT NULL (RL-FR-13).
- The IR digest no longer depends on Go map order when several approved contracts apply to one
  service version; conflicting channel shapes from two approved contracts are an UNKNOWN instead of
  a silent last-wins choice (RL-NFR-05, RL-FR-10).
- `scripts/compose-init.sh`, `compose-smoke.sh` and `bench/fairness.sh` on Git Bash for Windows: the
  health probe no longer uses `curl -o /dev/null`, which fails under `MSYS_NO_PATHCONV=1`, and the
  fairness output directory is mounted by its Windows path.
- Release workflow: both macOS planner targets are built on one macOS runner (x86_64 cross-compiled
  on arm64), so scarce hosted macOS capacity cannot hold back a release.
- Web UI dependencies: next 15.5.31, react 19.1.10, jsdom 27.4.0, sharp 0.35.6, postcss 8.5.35;
  vitest 4.1.12 and yaml 2.9.1 in the SDK and web dev dependencies (RL-NFR-19).
- Plugin files are read through a root-scoped, size-bounded handle (RL-FR-33).
- Python SDK `Approvable` uses the JSON key `class` (it declared `class_`).

## [0.1.0] - 2026-12-22

First complete build against the Master specification 1.0-draft (2026-11-20).

### Added
- Rust transition IR, bounded planner with partial-order reduction, invariant checker, solver
  protocol (built-in finite engine, SMT-LIB export) and ddmin counterexample reducer.
- Go control plane: immutable releases with digest pinning, inventory and DDL classifier,
  IR compiler, Docker lab launcher with isolated networks and reaper, deterministic fixtures,
  typed workloads, oracle, resumable backfill, rehearsal with recovery ladder (rollback,
  reverse migrations, forward, restore with declared loss), durable campaigns with leases,
  signed Rollout Plan Bundles with offline replay.
- REST API (OpenAPI), CLI with documented exit codes, MCP server (stdio and Streamable HTTP),
  GitHub/GitLab webhooks, RehearsalRun operator, declarative plugin host.
- Web UI in English and Russian; Python and TypeScript SDKs; optional AI suggestion package.
- Container image, Compose profile, Helm chart, kind profile, CI workflows.
- RolloutBench v0 (model level): 0 false MODEL_PASS on 59 unsafe orders; baseline accepts 9.

- Lab faults: `delay` adds per-direction latency and jitter through an unprivileged lab-owned TCP
  proxy (ADR 0007), `stall` pauses the target, `workerInterrupt` kills a replica mid-window and
  records loss and recovery (RL-FR-19).
- Events and caches: single-node KRaft Kafka broker with exact per-partition lag, RabbitMQ topic and
  fanout exchanges with bindings, JSON and Avro single-object encodings, old-format payload corpus
  replay, deterministic out-of-order delivery where contracts allow it, cache key patterns, seeds and
  flags from contracts, Memcached (ADR 0008; RL-FR-16, RL-FR-17).
- Databases: PostgreSQL 16 and 17 profiles, hardened MySQL 8 lab database with a SELECT-only oracle
  account, Flyway and Alembic in digest-pinned non-root runner containers, `compose-mysql` runtime
  (RL-FR-11, RL-FR-13, RL-FR-20).
- gRPC contracts: proto and FileDescriptorSet parsing, wire-compatibility rules, unary gRPC workload
  actions and `grpc.health.v1` readiness (RL-FR-15).
- Reference apps: Go net/http API with a RabbitMQ worker and a NestJS API sharing the warehouse
  release; inventory recognises their routes and message producers and consumers (RL-FR-04, RL-FR-12).
- Reference workers: Go Kafka worker (franz-go consumer group, offsets committed after the idempotent
  insert) and NestJS RabbitMQ worker with manual acks; `rolloutlab init --example` offers every reference
  project (RL-FR-12, RL-FR-16, RL-FR-29).
- Migrations: Flyway repeatable and undo scripts, Alembic merge, branch and `depends_on` revisions,
  resumable batched backfill on MySQL, Flyway and Alembic runner pods on Kubernetes under restricted Pod
  Security, atomic MySQL restore through a verified scratch load and one `RENAME TABLE` swap (RL-FR-13).
- Kubernetes lab: proxy delay and stall, Kafka, Memcached and network-policy partitions on kind;
  pinned images are checked for shipped VOLUME content on the node (RL-FR-35).
- RolloutBench OSS scenarios from umami (MIT), miniflux (Apache-2.0) and supabase/auth (MIT) at pinned
  upstream commits with vendored files and a verifying fetch script; comparison with squawk, eugene and
  pgroll on the same migrations (RL-NFR-06, RL-T-08).
- Release workflow: multi-platform binaries and container image, keyless cosign signatures, SPDX SBOMs and
  build provenance (RL-FR-36, SD-11).

### Verified
- Full warehouse campaign from the container image: planned order `TESTED_PASS` (two matching
  runs, rollback tested at step 2, forward at step 4); the pull-request order `OBSERVED_UNSAFE`
  after 3 steps; bundle replay reproduces the verdict.
- umami v2.10.2 to v2.11.0 go/no-go in the Docker lab: the upstream order is `OBSERVED_UNSAFE`, the
  planned order (add column, roll, backfill, NOT NULL) is `TESTED_PASS` with rollback tested at steps 2
  and 4. For miniflux and supabase/auth no order passes without a code change.

### Changed
- Source files under a project's `sourcePaths` are analysed and snapshotted up to a server-side hard cap
  (default 64 MiB, `ROLLOUTLAB_MAX_SOURCE_FILE_BYTES`; tree cap 256 MiB,
  `ROLLOUTLAB_MAX_SOURCE_TREE_BYTES`) instead of 4 MiB; a larger file is digested and reported as a
  service unknown; the analysed source bytes of a release are limited (128 MiB, `ROLLOUTLAB_MAX_SOURCE_RELEASE_BYTES`), source scanning is linear in file size and bundle export refuses with `RESOURCE_LIMIT` what import would refuse. A `windows-latest` CI job runs the Windows signing key DACL tests (RL-FR-27,
  RL-FR-04, RL-FR-10, RL-T-02).
- `rolloutlab gate` decides from the gate recorded with the campaign's own policy and adds the
  builtin policy as a floor no registry policy can relax (verdict `TESTED_PASS`; `UNSAFE`/`UNKNOWN`
  recovery never passes; a passing rollback experiment is required unless a forward-only approval
  is recorded locally under a policy with `allowForwardOnly`). `--forward-only-approved`
  was removed (now exits 2): forward-only risk must be accepted in RolloutLab under policy.
  `gate --bundle` requires `--expect-spec-digest` and checks `--project` (RL-FR-27, RL-FR-28).
- `token create --server` creates CI tokens on the server; `doctor --require-lab` fails when no
  lab runtime is reachable; `scripts/rolloutlab-docker.sh` runs the CLI inside the image.
- Compose: `compose-init.sh` detects `DOCKER_GID` and writes secrets readable by the container
  users (0644 in a 0700 directory). Helm: `api.tls.secretName` is implemented, `worker.labMode`
  accepts only `model-only`, OIDC egress on 443 when an issuer is set, only to the explicitly
  listed `api.oidc.egressCIDRs` (empty by default; the chart fails without them and rejects
  `0.0.0.0/0`); kind installs the operator
  only with a token.
- `just test-lab` runs inside a container like CI; `example-images` also pulls PostgreSQL.
- `scripts/spec/check.py`: exact test-declaration matching, JSON Schema 2020-12 structural meta
  check, stale-evidence check, `just spec-trace|spec-contract-check|spec-release-check`.

### Fixed
- Verdict integrity: unmodelled lab components and inventory gaps are listed in
  `result.coverage.gaps` (`unmodeledLabComponent`, `unmodeledInventory`, detail `UNKNOWN: ...`)
  and turn a lab pass into `INCONCLUSIVE` instead of `TESTED_PASS`; the web UI shows them as
  unknown (RL-FR-10, RL-T-09). Source files over 4 MiB are reported as service unknowns instead
  of being scanned as empty (RL-FR-04). In strict mode the RehearsalRun operator never reports
  exit `0` without a complete passing gate; an advisory RehearsalRun always reports exit `0` with
  `gatePassed: false` unless the gate passed (RL-FR-35). A stored zero-value gate decision fails
  closed.
- Planner/IR: a migration that removes anything cannot be declared `irreversible: false`.
  Irreversibility follows the implementation clarification in section 8.4 of the Master (awaiting
  owner approval, SD-01): a barrier is a migration that removes anything, or has no approved rollback and
  backfills into a pre-existing column, or has no approved rollback and uses an opaque adapter
  (kind neither `sql` nor `backfill`) that declares no adds and no removes. The planner reports
  `INCONCLUSIVE` with the gap `enumerationIncomplete` (also a clarification in 8.4) when the goal is reachable but no candidate
  survives; the rollback policy no longer crowds out a compliant plan (also with partial-order
  reduction); counterexample replay rejects paths through states the explorer stops at. The IR
  JSON Schema mirrors the Rust caps and identifier rule (drift tests on both sides); an explicit
  empty `dependsOn` survives JSON; unknown or cyclic migration dependencies are rejected before
  planning (RL-FR-07, RL-FR-09, RL-FR-24, RL-FR-26).
- Recovery: sparse recovery windows are extended by up to 3 deterministic rounds and every
  invariant must be evaluated and pass; destructive or unparsed down scripts are never
  `ROLLBACK_TESTED`; trial infra errors are `INCONCLUSIVE`; a restore resets the old topology; the
  restore recovery plan uses pre-recovery writes; ack exclusion is by ledger entry (RL-FR-21,
  RL-FR-23).
- Lab isolation: health paths must be absolute on-instance paths and lab HTTP clients never
  follow redirects; credentials in option strings and query strings are scrubbed; broker URLs
  always get the lab identity; out-of-scope third-party services start on a read-only rootfs;
  control listeners skip lab subnets; stale labs of a retried campaign are replaced; a queued
  campaign whose runtime has no lab implementation is `UNSUPPORTED` when picked up (RL-FR-11,
  RL-NFR-12).
- Reaper: runs in every worker process including `mcp` and local CLI campaigns, lists lab objects
  before snapshotting ownership, never reaps labs under a live lease and protects lapsed leases
  for 5 minutes; an interrupted local campaign is cancelled and its labs reaped (RL-NFR-10,
  RL-FR-34). `RunToCompletion` returns on a cancelled or expired context instead of looping.
- Bundles: `signing.key` is created race-free with mode `0600` (exclusive-create fallback without
  hard links) and refused with group/other bits on POSIX; trust anchors must be full
  fingerprints (legacy 16-hex ids refused at startup); unparsable or non-RFC 3339 manifest
  timestamps are rejected; revoked bundles are never served (REST `409` with `fields.revoked`,
  MCP `export_verified_plan` reports `revoked`, the UI shows the reason) (RL-FR-26, RL-FR-27).
- Storage and campaigns: the personal-mode data dir lock reports real contention as `CONFLICT`
  and lock failures as `INTERNAL`; a failed persist rolls back the in-memory change; retries do
  not rewrite the attempt; finish is fenced on terminal campaigns; heartbeats check the attempt;
  a shutdown release is not counted as a crash; approvals during revalidation are not lost;
  `boot.Open` releases the store lock on later start-up failures; an unreadable
  `ROLLOUTLAB_DATABASE_URL_FILE` fails loudly (RL-NFR-09, RL-NFR-20). While a server holds the
  lock, only `status`, `matrix`, `gate`, `recover-check`, `report`, `cancel`, `export` and `token`
  can be sent to it with `--server`/`--token` (the bootstrap token in `$ROLLOUTLAB_HOME/bootstrap-token`
  or a server-created token); the guides and the `--server` help now say so.
- Access: `token list` and `token revoke` (local or `--server`) and SDK
  `listServiceTokens`/`revokeServiceToken`; owner demotion cannot leave a project without an
  owner; a replay release cannot be started directly; `capabilities` reports the engine's lab
  runtimes (RL-FR-01, RL-FR-28).
- Operations: `doctor` reports the `metadata-store` check; `just compose-smoke` and the CI job
  `compose-smoke` exercise the Compose stack under the separate project `rolloutlab-smoke`;
  `serve` exits `5` when the Docker lab network list fails. Helm `worker.labMode` accepts only
  `model-only` (`dedicated-runner` removed).
- Web: the same-origin proxy forwards member subjects with `+`, `@` and other e-mail characters as
  one path segment; problem `fields` are exposed on `ApiError`.

### Fixed (gate, revocation and worker slots)
- One strict gate on every surface: results carry the live campaign state and verdict, and a stored
  passing gate is reported as passing only for a `COMPLETED` `TESTED_PASS` campaign
  (`policy.CampaignGate`) in REST `/results`, REST `/gate` (now also `state`, `passed`, `exitCode`),
  CLI `gate`/`report`, MCP `get_run_status`/`export_verified_plan` and the operator; advisory
  failures map to their strict exit code everywhere (RL-FR-22, RL-FR-28, RL-FR-30, RL-FR-35).
- Bundle revocation lookups fail closed: a store error or an unreadable record makes an uploaded
  bundle neither valid nor trusted and refuses its replay; revocation recorded in another project
  of this server is honoured (RL-FR-26, RL-FR-27).
- `ROLLOUTLAB_TRUSTED_KEYS` is also used when the engine retries or resumes a replay campaign
  (RL-FR-27).
- Per-project campaign slots: a live holder of another worker or attempt is never taken over and a
  failed claim releases only its own reservation, so racing workers cannot exceed
  `maxConcurrentCampaigns`; a stale claim listing is not reused (RL-NFR-01).
- `serve --listen <host name>` binds the addresses that were checked against the lab networks
  instead of resolving the name again (RL-FR-11, RL-NFR-12).
- Inventory reports symlinks and special files in source trees with the reason they were excluded
  instead of "exceeds MaxFileBytes" (RL-FR-04).

### Added (operations, recovery and plugins)
- Notifications go through an atomic outbox: state, events and outbox rows commit together and a
  dispatcher delivers them (RL-NFR-09); `maxParallelLabs` is a per-project budget across
  campaigns (RL-NFR-01).
- User tokens can be listed and revoked (`GET/DELETE /v1/tokens`, `token list|revoke --user`); a
  revoked bootstrap token is rotated at the next start (RL-FR-01).
- Lab hardening: read-only root filesystem for every container, declared writable paths as
  size-capped tmpfs, an UNKNOWN note when an image ships content under a `VOLUME`, and
  value-based credential scrubbing of lab environments (RL-FR-11, RL-NFR-12).
- The registry policy is an approvable resource; unapproved, it applies only with the builtin
  floors (RL-FR-26). The `signing.key` DACL is checked and restricted on Windows (RL-FR-27).
- On-demand recovery trials for a candidate of a finished campaign (REST, CLI
  `recovery-trials`, SDKs); they never gate as pass (RL-FR-29).
- Campaign artifact deletion with legal hold and an hourly retention sweep (`artifacts
  delete|hold|release`, REST); event data is redacted, metadata and audit stay (RL-FR-34).
- Contract adapters (OpenAPI 3, AsyncAPI 2) and local runtime adapters as data plugins with
  conformance suites (RL-FR-33).
- Timed restore drill `scripts/drills/restore-drill.sh` (measured RTO 11 s on the reference data
  set) and a 50-client metadata load test (p95 71 ms on PostgreSQL); see `docs/benchmarks/`
  (RL-NFR-11, RL-NFR-07).

### Added (event channels, caches and web screens)
- RabbitMQ broker and Redis-protocol cache in the lab, runtime profile `compose-pg-rabbitmq`,
  workload event publishing, queue-lag checks, flag and cache steps, and network timeout and delay
  faults (RL-FR-16, RL-FR-17, RL-FR-19). Kafka stays `UNSUPPORTED` in the lab.
- Read-after-write evidence counts only writes acknowledged before the window (RL-FR-23).
- Web: recovery lab, bundle inspect and replay, service graph, settings and operations screens, and
  a Playwright keyboard test (RL-FR-31, RL-NFR-18).

### Known gaps
- See `docs/specifications/traceability.yaml` (`status: partial`).
- Documented limitations: personal mode is single-process per data dir; the bundle gate does not
  compare `Manifest.Scope` beyond the spec digest and project (see `docs/guides/operations.md`,
  `docs/guides/deployment.md`, `docs/guides/ci-integration.md`).
