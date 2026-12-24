# Internal security review, December 2026

Date: 2026-12-22. Scope: [audit-scope.md](audit-scope.md). Requirement: RL-NFR-19.

This is the project's **own** review: automated scanners plus maintainer triage. It is **not an
independent security review**; RL-NFR-19 stays partial until a third party reviews the code.

## Scanners and versions

All scanners ran in pinned containers against the repository at branch `feat/rfc-sdk-audit`
(base `535d564`).

| Scanner | Version / image | Target |
|---|---|---|
| govulncheck | v1.11.0 in `golang:1.27.5-bookworm` | `./...` (root Go module) |
| gosec | commit `dac2dab` (2026-12-22) built in `golang:1.27.5-bookworm` | `./...`; the 2.24.6 release cannot load Go 1.27 packages |
| cargo audit | 0.23.0 in `rust:1.100.1-bookworm` (RustSec DB of 2026-12-22) | `Cargo.lock` |
| npm audit | npm 10 / 11 in `node:22-bookworm-slim` | `sdk/typescript`, `apps/web` lockfiles |
| pip-audit | 2.10.1 in `python:3.13-slim` | installed `ai[dev]` and `sdk/python[dev]` environments |
| trivy | `aquasec/trivy:0.77.0` | `fs` (vuln, secret, misconfig) on the repository; `image` on `ghcr.io/elmarnazarov/rolloutlab:0.1.0` (pulled from the registry, no Docker socket) |

Commands (from the repository root; on Windows hosts prefix `MSYS_NO_PATHCONV=1`):

```sh
docker run --rm -v "$PWD:/src" -w /src golang:1.27.5-bookworm sh -c \
  "go install golang.org/x/vuln/cmd/govulncheck@v1.11.0 && govulncheck ./..."
docker run --rm -v "$PWD:/src" -w /src rust:1.100.1-bookworm sh -c \
  "cargo install cargo-audit --locked --version 0.23.0 && cargo audit"
(cd sdk/typescript && npm audit); (cd apps/web && npm audit)
docker run --rm -v "$PWD:/src:ro" aquasec/trivy:0.77.0 fs --scanners vuln,secret,misconfig \
  --skip-dirs '**/node_modules' --skip-dirs 'benchmarks/oss/*/_upstream' /src
docker run --rm aquasec/trivy:0.77.0 image --image-src remote ghcr.io/elmarnazarov/rolloutlab:0.1.0
```

CI job `audit` (`.github/workflows/ci.yml`) now runs cargo audit, npm audit and pip-audit with
these pinned versions on every pull request; govulncheck already ran in the `go` job.

## Results and fixes

| # | Finding | Severity | Status |
|---|---|---|---|
| 1 | `apps/web`: next 15.5.4 (React flight RCE and 37 further advisories), postcss ≤ 8.5.22, sharp ≤ 0.35.5, parse5 via jsdom 27.0.0 | critical/high | **Fixed**: next 15.5.31, react/react-dom 19.1.10, jsdom 27.4.0, sharp 0.35.6, `overrides` postcss 8.5.35; vitest, tsc and `next build` pass |
| 2 | `sdk/typescript`, `apps/web` dev dependencies: vitest 3.2.4 → tinypool (prototype pollution to RCE), @vitest/mocker; yaml 2.8.1 (stack overflow) | critical/moderate (dev only) | **Fixed**: vitest 4.1.12, yaml 2.9.1; `npm audit` reports 0 vulnerabilities in both packages |
| 3 | Plugin loader read files by path after the directory walk (symlink swap could redirect a read outside the plugin; each file was read whole before the tree cap was checked) — gosec G122/G304 | medium | **Fixed**: reads go through `os.Root` and are bounded (`internal/plugins/plugins.go`, test `TestPluginReadsAreRootScopedAndBounded`) |
| 4 | Operator Role granted `watch` on `rehearsalruns` and `get, update` on the status subresource, none of which the operator uses | low (least privilege) | **Fixed**: get/list and status patch only (`deploy/helm/rolloutlab/templates/operator.yaml`, ADR 0009) |
| 5 | Python SDK `Approvable` declared key `class_`, which never matches the JSON key `class` | low (correctness) | **Fixed** with the OpenAPI conformance tests (RL-FR-29) |
| 6 | govulncheck | — | No vulnerabilities in called code |
| 7 | cargo audit (67 crates) | — | No advisories |
| 8 | pip-audit (`ai`, `sdk/python`) | — | No known vulnerabilities |
| 9 | trivy fs: root `go.mod`, `Cargo.lock`, SDK and web lockfiles | — | No vulnerabilities after fixes 1–2; no secrets found |
| 10 | trivy fs: example applications (`examples/warehouse-go/worker`: amqp091-go 1.10.0 incl. CVE-2026-77405 critical, x/net; `examples/warehouse-nestjs*`: multer, path-to-regexp; `examples/grpc-contracts`) | critical/high | **Fixed in 0.1.1** (see [follow-up](#follow-up-2026-12-22-release-011)): amqp091-go 1.17.0, x/net 0.65.0, NestJS 11.2.14; govulncheck, npm audit and trivy fs clean. The example images must be rebuilt and the Docker lab suites re-run by the owner |
| 11 | trivy image `ghcr.io/elmarnazarov/rolloutlab:0.1.0`: Debian 12.15 base packages, 227 findings (1 critical: zlib CVE-2023-45853 `will_not_fix`; 11 high in glibc, dpkg, gzip, acl, systemd libs, ncurses, perl-base, none with a Debian fix available); the Go and Rust binaries in the image have no findings | critical/high (OS) | **Fixed in 0.1.1** (see [follow-up](#follow-up-2026-12-22-release-011)): runtime stage `gcr.io/distroless/cc-debian13:debug-nonroot` pinned by digest; 41 findings remain (1 high, 28 medium, 12 low), **none with a fix available**. Takes effect for users when the owner tags and publishes v0.1.1 |
| 12 | gosec: 82 findings in project code (+3 in vendored upstream benchmark code). Triage: G104 unchecked `Close` on error paths (21); G304/G703 file paths from operator configuration or validated relative paths (21, one of them the plugin loader); G301/G302/G306 0755/0644 on lab inputs and replay files that lab containers running as other uids must read, no secrets are written there (17); G115 integer conversions bounded by schema caps or modulo (9); G705 "XSS" on JSON/zip/SSE responses with fixed content types (4); G101 `rolloutlab-ephemeral` sentinel and benchmark fixtures (3); G204 planner subprocess with fixed argv (2); G122 walk callbacks (2: the plugin loader and the `examples/internal/modarchive` build helper); G404 seeded jitter that must be reproducible (1); example app G102/G706 (2) | low–medium | **Accepted as false positives or by design**, except G122/G304 in the plugin loader (fix 3) |
| 13 | trivy misconfig: KSV-0118 on the API/worker Deployments (pod-level security context), web Deployment without resource requests/limits, `deploy/dev/rust.Dockerfile` and a benchmark Dockerfile without `USER` | high/low | **Accepted**: every container sets `rl.securityContext` (non-root, no privilege escalation, read-only root filesystem, all capabilities dropped); the two Dockerfiles are local toolchain and benchmark images, not shipped. Web resource limits are a follow-up |

## Follow-up 2026-12-22: release 0.1.1

Branch `feat/security-0.1.1` (base `b3b1c18`) closes findings 10 and 11. Same pinned scanners.

**Example applications (finding 10).**

| Module / app | Change | Before | After |
|---|---|---|---|
| `examples/warehouse-go/worker/v1`, `v2` (Go) | amqp091-go 1.10.0 → 1.17.0 | govulncheck: 10 called vulnerabilities each; trivy: 3 critical, 7 high, 1 medium each | 0 / 0 |
| `examples/grpc-contracts/app` (Go) | golang.org/x/net 0.60.0 → 0.65.0 (x/sys 0.51.0, x/text 0.45.0) | govulncheck: 0 called; trivy: 2 high, 2 medium | 0 / 0 |
| `examples/warehouse-nestjs/app/v1`, `v2`, `examples/warehouse-nestjs-worker/{app,worker}/v1`, `v2` (npm) | @nestjs/common, core, platform-express 11.1.6 → 11.2.14 (pulls fixed multer, path-to-regexp, file-type) | trivy: 8 high, 5 medium, 1 low each (multer 2.0.2, path-to-regexp 8.2.0, file-type 21.0.0, @nestjs/core 11.1.6) | npm audit (all and `--omit=dev`): 0; trivy: 0 |
| Other example and benchmark modules (`warehouse-go/app`, `warehouse-go-kafka/*`, `benchmarks/oss`, `examples/warehouse` requirements) | none | 0 | 0 |

Every Go example builds and passes `go vet`; every NestJS app builds with `tsc`;
`examples/modules.tar.gz` was regenerated with `go generate ./examples` and the root
`go test ./...` (which keeps the archive equal to the sources) passes. `trivy fs` on the whole
repository (`--skip-dirs '**/node_modules' --skip-dirs '**/_upstream'`) reports 0 vulnerabilities in
every lockfile and `go.mod`. Still open for these fixtures: their **runtime base images**
(`debian:12.12-slim`, `node:22.21.1-bookworm-slim`) are unchanged so that the lab benchmarks keep
comparable images; they run only on internal lab networks with synthetic data.

**Control-plane image (finding 11).** `deploy/docker/Dockerfile` runtime stage:
`gcr.io/distroless/cc-debian13:debug-nonroot@sha256:c366020d90478ea2a9deee4bc99aac7517a43728d717cf3b5e1c9b61a996b68f`
(glibc, libgcc, libstdc++, OpenSSL, CA certificates, tzdata and a static busybox under `/busybox`;
no package manager). The build adds a `rolloutlab` account (uid/gid 10001, the uid the Helm chart
and Compose files use) and the state directory owned by it.

Base images compared (same build, same trivy database):

| Runtime base | Total | Critical | High (distinct CVEs) | Fixable | Notes |
|---|---|---|---|---|---|
| `debian:bookworm-slim` (0.1.0) | 227 | 1 | 11 (7) | 0 | zlib CVE-2023-45853 `will_not_fix` |
| `debian:13.8-slim` | 209 | 0 | 52 (16) | 0 | util-linux family, sqlite, systemd libs, ncurses, dpkg, perl-base, glibc |
| `gcr.io/distroless/cc-debian13:nonroot` | 41 | 0 | 1 (1) | 0 | no shell: breaks the README quick start, install guide step 6, `scripts/rolloutlab-docker.sh`, the bootstrap-token reads and the kind fairness step |
| `gcr.io/distroless/cc-debian13:debug-nonroot` (**chosen**) | 41 | 0 | 1 (1) | 0 | same packages as `nonroot` plus busybox, so every documented shell step keeps working |

The busybox in the debug variant (BusyBox v1.37.0, built 2024-09-26) is a static binary without
package metadata, so **trivy does not cover it**; it is reachable only through `docker exec`,
`kubectl exec` or `--entrypoint`, which already require control of the container. Moving to the
shell-less `nonroot` variant needs those documented steps rewritten first (follow-up).

Smoke test of the built image: `serve` starts and writes its state and bootstrap token as uid
10001, `doctor` reports the planner (`rolloutlab-planner/0.1.1`), data dir and CAS as ok,
`rolloutlab-labproxy` runs, and `--entrypoint sh` (`cd /tmp && rolloutlab init wh`, `cp -R`,
`sed`), `--entrypoint stat -c %g /var/run/docker.sock` and `exec ... cat` work as the docs use them.

| Image | OS | Critical | High | Medium | Low | Unknown | Total | With a fix |
|---|---|---|---|---|---|---|---|---|
| `ghcr.io/elmarnazarov/rolloutlab:0.1.0` (published) | Debian 12.15 | 1 | 11 | 108 | 97 | 10 | 227 | 0 |
| 0.1.1 build (`docker save` tarball, `trivy image --input`) | Debian 13.8 | 0 | 1 | 28 | 12 | 0 | 41 | 0 |

The remaining high finding is `libc6 2.41-12+deb13u6` CVE-2026-146838, status `affected` with no
Debian fix yet; the remaining packages are gcc-14-base, libc6, libgcc-s1, libgomp1, libssl3t64 and
libstdc++6. Zero fixable high or critical findings. The Go binaries and the bundled example
lockfiles in the image have no findings.

Commands:

```sh
docker build -f deploy/docker/Dockerfile -t rolloutlab-sec/rolloutlab:0.1.1 .
docker save -o rlsec.tar rolloutlab-sec/rolloutlab:0.1.1
docker run --rm -v "$PWD:/sp" aquasec/trivy:0.77.0 image --input /sp/rlsec.tar
(cd examples/warehouse-go/worker/v1 && govulncheck ./...)    # per Go module
(cd examples/warehouse-nestjs/app/v1 && npm audit)            # per NestJS app
```

## Limits of this review

- Automated scanners and one maintainer's triage; no manual penetration test, no fuzzing campaign
  beyond the existing property tests, no review of the lab runtimes on a dedicated cluster.
- Advisory databases as of 2026-12-22.
- **Independent review: not performed.** It remains an owner action (RL-NFR-19); this document and
  [audit-scope.md](audit-scope.md) are the hand-over pack for that reviewer.
