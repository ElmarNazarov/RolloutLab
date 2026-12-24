# Support policy

Requirements: RL-NFR-20 (supported version matrix with EOL dates and patch policy).

This document states which RolloutLab releases receive fixes, which dependency versions RolloutLab is
tested against, where those versions stand upstream, and how security fixes are delivered. The
tested combinations themselves are listed in [compatibility.md](compatibility.md); this document does
not widen them. Upstream dates were taken from the official sources listed under [Sources](#sources)
on 2026-12-22 and are quoted as the sources state them.

## RolloutLab releases

| Release | Date | Status |
|---|---|---|
| 0.1.2 | 2026-12-24 (see [CHANGELOG.md](../CHANGELOG.md)) | patch release (build provenance attestations, team lab host over mutual TLS, secret rotation, load shedding); current once tagged |
| 0.1.1 | 2026-12-22 | security patch release (distroless Debian 13 runtime image, example dependency fixes); current until 0.1.2 is tagged |
| 0.1.0 | 2026-12-22 | superseded by 0.1.1 |

Pre-1.0 policy (project policy):

- Only the latest `0.x` minor release receives fixes.
- Security fixes are released as a new patch release of the latest minor (for example 0.1.1).
- When a new minor is released, the previous minor receives security fixes only, for 90 days after
  the new minor's release date. After that it receives nothing.
- Semantic versioning applies from 1.0. Long-term support for 1.0 and later will be documented
  separately before 1.0 is released.

## Supported dependency versions

"RolloutLab-tested" is the version exercised in tests and CI for 0.1.0 (see compatibility.md for
the exact tests). "Upstream status" is the upstream project's own statement on 2026-12-22.

### Lab targets

| Component | RolloutLab-tested version | Upstream status (2026-12-22) | Upstream EOL date | Source |
|---|---|---|---|---|
| PostgreSQL 16 | 16.10 (`postgres:16.10-bookworm`) | supported; current minor 16.16 | November 9, 2028 | [postgresql.org versioning](https://www.postgresql.org/support/versioning/) |
| PostgreSQL 17 | 17.6 (`postgres:17.6-bookworm`) | supported; current minor 17.12 | November 8, 2029 | [postgresql.org versioning](https://www.postgresql.org/support/versioning/) |
| MySQL 8.4 LTS | 8.4.6 (`mysql:8.4.6`) | LTS series; 8.4.0 released 2024-04-30; LTS policy: 5 years Premier and 3 years Extended support | exact end dates could not be verified on 2026-12-22 (Oracle Lifetime Support Policy document returned HTTP 403; MySQL pages state durations, not dates) | [MySQL releases](https://dev.mysql.com/doc/refman/8.4/en/mysql-releases.html), [8.4.0 notes](https://dev.mysql.com/doc/relnotes/mysql/8.4/en/news-8-4-0.html), [MySQL support](https://www.mysql.com/support/) |
| Apache Kafka 3.9 (broker image) | 3.9.0 (`apache/kafka:3.9.0`) | not supported: downloads page lists 4.4.0, 4.3.2 and 4.2.2 as supported releases; 3.9.x is under archived releases (3.9.2, February 21, 2026) | not published by upstream (no dated EOL; bugfix releases "for supported releases only") | [Kafka downloads](https://kafka.apache.org/community/downloads/), [Time Based Release Plan](https://cwiki.apache.org/confluence/display/KAFKA/Time+Based+Release+Plan) |
| RabbitMQ 4.0 | 4.0 (`rabbitmq:4.0-alpine`) | end of community support; commercial support also ended | community support ended 30 Apr 2025; commercial support 30 Sept 2026 (stated as indicative) | [RabbitMQ release information](https://www.rabbitmq.com/release-information) |
| Redis 7.4 (Redis-protocol cache) | 7.4 (`redis:7.4-alpine`) | supported; Extended release (latest patch 7.4.12, 26 Oct 2026) | December 1, 2029 | [Redis Open Source version management](https://redis.io/docs/latest/operate/oss_and_stack/install/version-mgmt/), [7.4 release notes](https://raw.githubusercontent.com/redis/redis/7.4/00-RELEASENOTES) |
| Memcached 1.6 | 1.6 (`memcached:1.6-alpine`) | active series; latest listed 1.6.47 (2026-12-12) | not published by upstream (no support or EOL policy published) | [memcached release notes](https://github.com/memcached/memcached/wiki/ReleaseNotes) |
| Kubernetes (kind profile) | 1.34.0 (`kindest/node:v1.34.0`, kind v0.30.0) | end of life; maintained branches are 1.38, 1.37, 1.36 (release history also lists 1.35 as active, EOL 2027-02-28) | 2026-10-27 (final patch 1.34.13) | [kubernetes.io releases](https://kubernetes.io/releases/) |

### Control plane

| Component | RolloutLab-tested version | Upstream status (2026-12-22) | Upstream EOL date | Source |
|---|---|---|---|---|
| PostgreSQL (metadata store, Compose profile and CI) | 17.6 (`postgres:17.6-bookworm`) | supported; current minor 17.12 | November 8, 2029 | [postgresql.org versioning](https://www.postgresql.org/support/versioning/) |

### Toolchains

| Component | RolloutLab-tested version | Upstream status (2026-12-22) | Upstream EOL date | Source |
|---|---|---|---|---|
| Go | 1.27.5 (`golang:1.27.5-bookworm`) | supported (latest major; 1.27.5 released 2026-12-08) | supported until two newer major releases exist (until Go 1.29); no date published by upstream | [Go release policy](https://go.dev/doc/devel/release#policy) |
| Rust | 1.100.1 (`rust:1.100.1-bookworm`) | latest stable listed (released 2026-11-27); no LTS | only the most recent stable release receives support and security updates; no dates published | [Rust releases](https://doc.rust-lang.org/stable/releases.html), [Rust security policy](https://www.rust-lang.org/policies/security) |
| Python | 3.13 (`python:3.13-slim`) | security fixes only | 2029-10 (month only, as published) | [Python versions](https://devguide.python.org/versions/) |
| Node.js | 22 (`node:22-bookworm-slim`; examples 22.21.1) | Maintenance LTS | 2027-04-30 | [Node.js release schedule](https://github.com/nodejs/release#release-schedule) |

### Known upstream EOL in 0.1.0

On 2026-12-22 three tested versions are already past upstream end of life or community support:
Kubernetes 1.34 (kind node image), RabbitMQ 4.0 and Apache Kafka 3.9. PostgreSQL 16 and 17 images are
on supported majors but behind the current minors. Under the rule below, the next minor release moves
each of these to an upstream-supported version that has been tested, or removes it from the supported
matrix.

## EOL rule

- When an upstream version reaches end of life, RolloutLab removes it from the supported matrix in
  its next minor release.
- A removed version stays runnable. Lab results against it carry the `UNKNOWN` lab note described in
  [compatibility.md](compatibility.md) and never reach `TESTED_PASS` on that basis.
- RolloutLab never reports an EOL target as more supported than it was tested. A version is listed
  only with the support level that the tests and CI listed in compatibility.md actually establish.
- A version that has not been tested is not added to the matrix because upstream supports it.

## Security patch policy

### Scanning

- Go dependencies are scanned with `govulncheck` (`golang.org/x/vuln/cmd/govulncheck@v1.11.0`) in
  the `ci.yml` workflow on every run.
- Rust (`cargo audit`), npm (`npm audit`) and Python (`pip-audit`) dependency scanning are not run
  in CI for 0.1.0 (`npm ci` runs with `--no-audit`). Until they are added, advisories for those
  ecosystems are tracked by hand against the lock files.

### Target timelines

| Severity | Target |
|---|---|
| Critical, high | fixed in a patch release of the latest minor within 14 days of a fix being available upstream |
| Medium | fixed in the next minor release |
| Low | best effort |

The clock starts when an upstream fix is published (or when a fix in RolloutLab's own code is
possible). Fixes are not backported to older minors except under the 90-day rule above.

### Pinned images

- Toolchain and lab images are referenced by exact tag in the repository (Dockerfiles, CI workflows,
  Compose files, example manifests); the team Compose profile (`compose.team.yaml`,
  `metadata-pitr.Dockerfile`) pins its images by digest. A bump changes the tag or digest in every location in one change, updates
  [compatibility.md](compatibility.md) and this document, and must pass the CI jobs that exercise that
  image (for example `lab-db-matrix` for database images, `kind-e2e` for the kind node image).
- Image digests for a release are recorded with `rolloutlab release pin` in `rolloutlab.lock.json`;
  after a tag bump the digests are re-pinned and the release is re-approved, since approvals are bound
  to digests.
- CI tool images may be pinned by digest directly (for example the `actionlint` image in `ci.yml`);
  those digests are bumped by an explicit change, never by a floating tag.

### Reporting

Report vulnerabilities privately as described in [SECURITY.md](../SECURITY.md); do not open public
issues for undisclosed vulnerabilities.

## Sources

All accessed 2026-12-22.

- PostgreSQL versioning policy: https://www.postgresql.org/support/versioning/
- MySQL Reference Manual 8.4, MySQL releases (LTS support durations): https://dev.mysql.com/doc/refman/8.4/en/mysql-releases.html
- MySQL 8.4.0 release notes: https://dev.mysql.com/doc/relnotes/mysql/8.4/en/news-8-4-0.html
- MySQL support policy: https://www.mysql.com/support/
- MySQL EOL notices: https://www.mysql.com/support/eol-notice.html
- Oracle Lifetime Support Policy (could not be fetched, HTTP 403): https://www.oracle.com/support/lifetime-support/software.html
- Apache Kafka downloads (supported releases): https://kafka.apache.org/community/downloads/
- Apache Kafka Time Based Release Plan: https://cwiki.apache.org/confluence/display/KAFKA/Time+Based+Release+Plan
- RabbitMQ release information: https://www.rabbitmq.com/release-information
- Redis Open Source version management: https://redis.io/docs/latest/operate/oss_and_stack/install/version-mgmt/
- Redis product lifecycle (database version lifecycle): https://redis.io/docs/latest/operate/rs/installing-upgrading/product-lifecycle/
- Redis 7.4 release notes: https://raw.githubusercontent.com/redis/redis/7.4/00-RELEASENOTES
- Memcached release notes: https://github.com/memcached/memcached/wiki/ReleaseNotes
- Kubernetes releases: https://kubernetes.io/releases/
- Go release history and policy: https://go.dev/doc/devel/release#policy
- Rust release notes: https://doc.rust-lang.org/stable/releases.html
- Rust security policy: https://www.rust-lang.org/policies/security
- Python versions: https://devguide.python.org/versions/
- Node.js release schedule: https://github.com/nodejs/release#release-schedule
