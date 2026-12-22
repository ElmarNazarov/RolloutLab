# Security policy

## Reporting

Please report vulnerabilities privately to the maintainers (security contact to be published with
the first public release). Do not open public issues for undisclosed vulnerabilities. We aim to
acknowledge within 3 working days and to agree on a disclosure date within 90 days.

## Supported versions

Only the latest `0.x` minor release receives fixes until 1.0; after a new minor, the previous one
receives security fixes for 90 days. Supported dependency versions, their upstream end-of-life
dates and the patch timelines are in [docs/support-policy.md](docs/support-policy.md).

## Security model in one page

Full threat model: [docs/security/threat-model.md](docs/security/threat-model.md).

* **No production access.** RolloutLab has no deploy endpoint and never applies changes outside its
  own disposable lab. Kubernetes contexts are accepted only if named `kind-rolloutlab*`.
* **Lab isolation.** Labs run on internal container networks: no egress, no published ports, no
  privileged containers, no host mounts, no added capabilities; manifests that ask for any of that
  are rejected before launch. Environment values pointing outside the lab are dropped.
* **Untrusted inputs.** Repositories, manifests, webhook payloads, bundles, model output and plugins
  are parsed against strict schemas with size limits. Shell text found in inputs or produced by a
  model is never executed. Plugins are declarative data, installed only by a local administrator
  and activated by digest.
* **Authorization.** Every request is authorized per entity and project; non-members get "not
  found". Service tokens are project-bound and scope-limited; they cannot approve. Approvals are
  human, bound to digests, and invalidated by any input change.
* **Integrity.** Bundles are signed (Ed25519) and verified before inspection or replay; unknown
  signers are denied by policy. Trust anchors are full key fingerprints (`ed25519:<64 hex>`) or
  public keys; truncated ids are refused. Revoked bundles are never served.
* **Secrets.** Lab credentials are generated per lab. Secrets are referenced by environment or file
  name, never stored in documents, prompts, telemetry or bundles. AI redaction is tested with canaries.

## Operator responsibilities

The personal Compose profile mounts the Docker socket, which is root-equivalent on that host. Use
it only for your own trusted repositories. The Helm profile runs workers model-only by default. With
`worker.labMode: kube` the workers create lab namespaces in their own cluster: use a dedicated lab
cluster or dedicated lab nodes, never a production cluster (see docs/guides/deployment.md). Team
installs should use OIDC, terminate TLS, and keep PostgreSQL and the CAS (volume or S3 bucket)
backed up; the team Compose profile archives the metadata WAL for point-in-time recovery
(docs/operations/pitr.md). Startup refuses metadata migrations that do not match the digests
pinned in the release (docs/operations/upgrade.md). Keep
`signing.key` at mode `0600` (start-up fails with `POLICY_DENIED` otherwise on POSIX hosts; on
Windows the ACL is not checked). Revoke leaked service tokens with `rolloutlab token revoke`;
user tokens are disabled by removing their project memberships.
