# Security audit scope

Scope and entry points for a security review of RolloutLab (RL-NFR-19). This page prepares an
independent review; it is not one. Findings of the project's own automated scans are in
[internal-review-2026-12.md](internal-review-2026-12.md).

## In scope

| Component | Code | Notes |
|---|---|---|
| Control plane: REST API, auth, RBAC, project isolation | `internal/api`, `internal/auth`, `internal/app`, `internal/policy` | `/v1`, OpenAPI in `internal/api/openapi.yaml` |
| Campaign engine and worker (leases, idempotency, retention) | `internal/campaign`, `internal/storage` | PostgreSQL (team) or file-backed store (personal) |
| Release import and inventory (untrusted repositories) | `internal/releases`, `internal/inventory`, `internal/fixtures` | static analysis only; nothing from a repository is executed on the host |
| Planner (Rust, separate process) | `crates/`, `internal/compiler/planner.go` | JSON over stdin/stdout, timeout and output cap |
| Lab launcher and runtimes | `internal/lab`, `internal/labdb`, `internal/rehearsal`, `cmd/labproxy` | Docker internal networks; kube lab namespaces |
| Workload and oracle runner | `internal/workload`, `internal/oracle` | talks only to allowlisted lab endpoints |
| Bundles: export, signing, import, replay | `internal/bundle` | ed25519 signatures, zip limits, untrusted on import |
| Plugins (data only) | `internal/plugins` | no plugin code is executed |
| MCP server (stdio and Streamable HTTP) and the evidence viewer MCP App | `internal/mcpserver` | no approval tool; read-only `ui://` resource |
| Webhook receiver and CI integrations | `internal/integrations`, `internal/api` | HMAC (GitHub) and token (GitLab) verification |
| Kubernetes operator and Helm chart | `internal/operator`, `cmd/operator`, `deploy/helm/rolloutlab` | namespaced RBAC |
| Web UI and its server-side proxy | `apps/web` | token in an HTTP-only cookie, never in the browser bundle |
| AI hypothesis helper (optional, off by default) | `ai/` | output is untrusted data, never commands |
| SDKs | `sdk/python`, `sdk/typescript` | conformance-tested against the OpenAPI document |
| Release supply chain | `.github/workflows/release.yml`, `scripts/release/` | SHA-pinned actions, syft SBOMs, keyless cosign |

Out of scope: the example applications under `examples/` and the benchmark scenarios under
`benchmarks/` as products (they are lab fixtures that run only inside the isolated lab), and the
third-party upstream sources vendored for benchmarks (`benchmarks/oss/*/_upstream`).

## Threat model

[threat-model.md](threat-model.md) lists assets, attacker assumptions, the threat matrix (entry,
mitigation, verification ID, residual risk) and verdict-integrity rules. The technical specification §11
(private) is the project-specific safety and failure matrix; `SECURITY.md` is the one-page summary.

## Trust boundaries

1. **Client → control plane.** Bearer tokens (hashed with SHA-256 at rest), OIDC sessions, project
   scopes. Approvals require an authenticated human principal; service tokens cannot approve.
2. **Control plane → planner.** Separate process, versioned JSON validated against JSON Schemas on
   both sides, wall-clock timeout and output size cap (ADR 0001).
3. **Worker → lab runtime.** The worker creates lab networks marked `internal` (no egress) or
   lab namespaces with default-deny network policies and restricted Pod Security. Guests cannot
   reach the API, MCP or webhook listeners (`serve` binds only non-lab interfaces).
4. **Lab guest → evidence.** Observations are sanitized before they reach the CAS; traces are
   referenced by digest.
5. **Imported bundle → replay.** Manifests and signatures are validated before anything runs;
   scripts inside a bundle are never executed as shell text (CONTRIBUTING.md engineering rule).
6. **Model provider.** Off by default; when enabled, only sanitized snippets leave the host after
   opt-in; model output is schema-validated data with provenance.
7. **MCP host → server.** Server-side project scopes on every tool and resource, opaque validated
   resource IDs, bounded outputs, no approval tool, lab-only effects.
8. **Webhook sender → receiver.** Signature or token verified in constant time; deliveries are
   de-duplicated.
9. **Operator → Kubernetes API.** In-cluster configuration only; get/list on `rehearsalruns` and
   patch on `rehearsalruns/status` in its own namespace (ADR 0009).

## Where secrets live

| Secret | Location | Never in |
|---|---|---|
| Metadata store DSN | file named by `ROLLOUTLAB_DATABASE_URL_FILE` (Compose/Helm secret mount) | environment dumps, logs |
| API tokens | shown once at creation; stored as SHA-256 hashes | responses after creation, logs |
| Bundle signing key | `<data dir>/signing.key`, mode 0600 (Windows: owner-only DACL) | bundles, evidence |
| Webhook secrets | env var or secret mount named by the integration's `secretEnv`; only the name is stored | metadata store, UI |
| OIDC client configuration | Helm values / environment | browser bundle |
| Web UI session token | HTTP-only cookie set by the server-side proxy | browser JavaScript |
| AI provider key | `ROLLOUTLAB_AI_API_KEY` (optional) | prompts, evidence |
| Lab credentials | generated per lab (`rolloutlab-ephemeral`), synthetic data only | real systems |
| Release signing | GitHub OIDC keyless cosign; no long-lived key | repository |

## Lab isolation

Docker profile: per-lab internal networks, no published ports, read-only root filesystems where the
image allows, dropped capabilities, no Docker socket inside guests, size-capped writable paths, lab
reaper for leaked resources. Kube profile: a namespace per lab with restricted Pod Security,
default-deny network policies, quotas, no service-account tokens in guests, lab-scoped worker RBAC
and a ValidatingAdmissionPolicy. A Kubernetes namespace is not treated as a security boundary for
hostile workloads; dedicated lab nodes are required for that (open gap, RL-FR-35).

## Bundle import

Zip entries are bounded (count, per-entry and total size), paths are normalized and must stay
inside the replay directory, duplicate entries are rejected, the manifest is validated against its
JSON Schema, signatures are checked against trusted keys, revoked bundles are refused, and nothing
from the bundle is executed directly.

## MCP

Tools are project scoped through the same service layer as REST. Effectful tools only start or
cancel lab jobs; there is no approval or deploy tool. Resource URIs match a strict pattern. The
optional evidence viewer (`ui://rolloutlab/evidence-viewer.html`) is static HTML with a
deny-by-default CSP that renders the `view_evidence` result and has no actions.

## Webhooks

`POST /v1/webhooks/{project}/{integration}`: GitHub `X-Hub-Signature-256` (HMAC-SHA256) or GitLab
`X-Gitlab-Token`, constant-time comparison, delivery de-duplication, project-scoped integration
lookup; publication back to the forge only when the owner authorizes it.

## Suggested review focus

1. Lab escape and egress (Docker and kube runtimes, proxy pods).
2. Project isolation and IDOR across REST, MCP, SSE and the web proxy.
3. Bundle import and replay with hostile archives.
4. Verdict integrity: any path that reports a pass without evidence.
5. Supply chain of the release workflow.
