# Internal security review, December 2026

Date: 2026-12-22. Scope: [audit-scope.md](audit-scope.md). Requirement: RL-NFR-19.

This is the project's **own** review: automated scanners plus maintainer triage. It is **not an
independent security review**; RL-NFR-19 stays partial until a third party reviews the code.

## Scanners and versions

All scanners ran in pinned containers against the repository at branch `feat/rfc-sdk-audit`
(base `765a250`).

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
| 10 | trivy fs: example applications (`examples/warehouse-go/worker`: amqp091-go 1.10.0 incl. CVE-2026-77405 critical, x/net; `examples/warehouse-nestjs*`: multer, path-to-regexp; `examples/grpc-contracts`) | critical/high | **Open, not fixed here**: these are lab fixtures that run only on internal lab networks with synthetic data and are not part of the product image. Upgrading them changes the pinned image digests in their `rolloutlab.lock.json` and needs the Docker lab suites re-run; tracked as follow-up |
| 11 | trivy image `ghcr.io/elmarnazarov/rolloutlab:0.1.0`: Debian 12.15 base packages, 227 findings (1 critical: zlib CVE-2023-45853 `will_not_fix`; 11 high in glibc, dpkg, gzip, acl, systemd libs, ncurses, perl-base, none with a Debian fix available); the Go and Rust binaries in the image have no findings | critical/high (OS) | **Open**: needs a base-image change (for example a distroless `cc` or Debian 13 runtime stage) and a release; the runtime stage only needs glibc and CA certificates. Owner decision because it changes the published image |
| 12 | gosec: 82 findings in project code (+3 in vendored upstream benchmark code). Triage: G104 unchecked `Close` on error paths (21); G304/G703 file paths from operator configuration or validated relative paths (21, one of them the plugin loader); G301/G302/G306 0755/0644 on lab inputs and replay files that lab containers running as other uids must read, no secrets are written there (17); G115 integer conversions bounded by schema caps or modulo (9); G705 "XSS" on JSON/zip/SSE responses with fixed content types (4); G101 `rolloutlab-ephemeral` sentinel and benchmark fixtures (3); G204 planner subprocess with fixed argv (2); G122 walk callbacks (2: the plugin loader and the `examples/internal/modarchive` build helper); G404 seeded jitter that must be reproducible (1); example app G102/G706 (2) | low–medium | **Accepted as false positives or by design**, except G122/G304 in the plugin loader (fix 3) |
| 13 | trivy misconfig: KSV-0118 on the API/worker Deployments (pod-level security context), web Deployment without resource requests/limits, `deploy/dev/rust.Dockerfile` and a benchmark Dockerfile without `USER` | high/low | **Accepted**: every container sets `rl.securityContext` (non-root, no privilege escalation, read-only root filesystem, all capabilities dropped); the two Dockerfiles are local toolchain and benchmark images, not shipped. Web resource limits are a follow-up |

## Limits of this review

- Automated scanners and one maintainer's triage; no manual penetration test, no fuzzing campaign
  beyond the existing property tests, no review of the lab runtimes on a dedicated cluster.
- Advisory databases as of 2026-12-22.
- **Independent review: not performed.** It remains an owner action (RL-NFR-19); this document and
  [audit-scope.md](audit-scope.md) are the hand-over pack for that reviewer.
