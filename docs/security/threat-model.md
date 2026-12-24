# Threat model

Scope: RolloutLab control plane, lab runtime, interfaces (REST, CLI, MCP, webhooks, UI), bundles,
AI package and plugins. Out of scope: the security of the user's own applications (they run only in
the lab) and of the container engine itself.

## Assets

Project registries and release inputs; approvals; campaign evidence and bundles; the bundle
signing key; service tokens and OIDC sessions; webhook secrets; lab credentials; the host running
the lab.

## Attacker assumptions

A1 an external party controlling a webhook payload or a pull request's files; A2 a member of
another project; A3 a malicious or compromised model provider / prompt-injected text; A4 a guest
workload inside the lab trying to escape or reach the network; A5 a malicious plugin or bundle
author; A6 a network attacker between client and server.

## Threat matrix

| # | Threat | Entry | Mitigation | Verification | Residual risk |
|---|---|---|---|---|---|
| T1 | Cross-project read/write (IDOR) | REST, MCP, artifacts | per-entity authorization, not-found for non-members, project-bound tokens | RL-T-01: `TestRBACAndIsolation`, `TestMCPTools`, `TestAPIFlow`, store conformance | bugs in new endpoints; covered by the route-level authz test |
| T2 | Guest escape / host access | lab manifests, compose files | manifests built only by the control plane; privileged, host mounts, capabilities, host network, published ports rejected | RL-T-10: `TestHostileComposeRejected`, `TestManifestRejections` | container-engine vulnerabilities; Docker socket on the personal profile is root-equivalent (the team profile refuses it, T16) |
| T3 | Egress / external side effects from the lab | guest workloads, env values, health paths | internal networks without gateway; env values pointing outside are dropped; health paths stay on the instance and lab HTTP clients never follow redirects | RL-T-18: `TestDockerLabLifecycle`, `TestRewriteEnvDropsExternal`; RL-T-10: `TestHostileHealthPathRejected`, `TestRunnerDoesNotFollowRedirects` | DNS-free covert channels through the shared engine are not modeled; every lab container (infra included) has a read-only rootfs with size-capped tmpfs writable paths (`TestInfraContainersReadOnlyRootfs`, `TestDockerInfraReadOnlyAndShippedVolumeContent`); the credential scrubber is a heuristic (key names, embedded assignments, JSON keys, token shapes: `TestRewriteEnvDropsEmbeddedCredentials`) |
| T4 | Executing attacker-supplied shell | registry files, bundles, model output, plugins | no execution path for shell text; backfills and workloads are typed; plugins are data | `TestValidateRejectsExpressions`, `test_schema_rejects_unknown_fields_and_shell`, `TestHostilePluginsDenied`, `rejects_shell_like_targets` | — |
| T5 | Prompt injection makes AI approve or run things | source snippets | AI output is untrusted typed data; suggestions are never approved; no tool to approve | RL-T-04, RL-T-28: `test_prompt_injection_in_source_cannot_approve_or_execute` | misleading suggestions still need human review |
| T6 | Secret leakage to model, telemetry, bundles | AI redaction, exports | redaction with canaries, secrets referenced by name, lab-generated credentials | RL-NFR-13: `test_redaction_canaries_never_reach_provider` | secrets embedded in unusual encodings |
| T7 | Tampered or forged bundle | import, replay | Ed25519 signatures over manifest and file digests, trusted signer list, path validation | RL-T-24: `TestTamperDenied`, `TestTrustUsesFullFingerprint`, `TestTruncatedTrustedKeyRefused`, `TestSigningKeyPermissionsAndCreationRace` | compromise of the signing key on the host; the Windows DACL check (`TestKeyACLProblem`) has not run on a Windows host |
| T8 | Replay or duplicate webhook triggering double work | webhooks | HMAC/token verification, delivery de-duplication, idempotency keys | RL-T-25: `TestWebhook` | — |
| T9 | Input drift after approval (confused deputy) | release inputs | digests of every input; approvals bound to digests; drift invalidates results | RL-T-02: `TestDriftDetected`, `TestReplayReleaseIsNotStartableDirectly` | the policy file comes from the PR-editable registry snapshot and is not an approvable class, so a PR can relax `requireRollbackTested` or `requiredApprovals` |
| T10 | Supply chain: plugin update silently changes behaviour | plugins | explicit local install, digest pins, re-hash on load, capability-change refusal | `TestInstallUpdateAndTamper` | reviewers must read the plugin's data rules |
| T11 | Denial of service | large inputs, planner, labs | size limits, bounded planner (states, depth, timeout), budgets clamped by server caps, lab leases and reaper | RL-T-09, `TestEffectiveBudgetClamped`, `TestPlannerTimeout`, `TestLeaseRecovery` | resource exhaustion on the shared Docker host |
| T12 | Credential theft in the browser | web UI | token only in an HTTP-only cookie behind a same-origin proxy with Origin checks; CSP | UI code review; `apps/web/app/api/rl/[...path]/route.ts` | XSS in dependencies |
| T13 | Plaintext token interception | API | loopback by default; TLS or explicit behind-proxy flag required otherwise; SDKs refuse plain HTTP to non-loopback hosts | `test_plain_http_only_on_loopback`, TS SDK test | misconfigured proxies |
| T14 | Production impact | any | no deploy endpoint; Kubernetes contexts limited to `kind-rolloutlab*`; operator only creates campaigns | `TestKubeContextGuard`, `TestInClusterOnly` | — |
| T15 | Lab pods share nodes with other workloads (a Kubernetes namespace is not a security boundary, specification section 11) | kube lab | dedicated sandbox nodes: lab pods carry the lab node selector and tolerations; with `requireDedicatedNodes` the worker refuses a lab when no node carries the lab labels, a labelled node is not tainted for the lab, or no lab node is Ready, and refuses a lab pod bound to any other node; the control plane has a required anti-affinity to lab nodes; refusals are infrastructure errors, never a pass | RL-NFR-12, RL-T-29: `TestKubeRuntimeRequiresDedicatedNodes`, `TestKubeRuntimeRefusesPodOnSharedNode`, `TestKubeLabPodsCarryPlacement`, `TestKindDedicatedLabNodes`; `scripts/dev/kind-e2e.sh` placement and refusal steps on a multi-node kind cluster (CI job kind-e2e) | proved on kind only (one lab node); a real dedicated cluster (node pools, other CNIs, kernel isolation between lab pods on the same node) has not been exercised; lab pods of different labs still share the lab nodes' kernel |
| T16 | Docker socket or engine API in the team profile (root on the host for whoever holds it) | worker, control plane, lab host | team profile (`ROLLOUTLAB_PROFILE=team`): `serve` and `worker` refuse a local socket (configured, default or merely mounted) and runtime-plugin sockets with `UNSUPPORTED`; labs run on a dedicated lab host whose engine the worker reaches over tcp with mutual TLS (CA-verified server certificate, client certificate); plain tcp is refused in every profile; `doctor` reports the transport and fails on a socket; `compose.labhost.yaml` removes the socket mount; firewall limits port 2376 to the worker network (docs/guides/lab-host.md) | RL-NFR-12, RL-NFR-20: `TestEngineConfigTeamRefusesSocket`, `TestEngineConfigRefusesPlainTCP`, `TestEngineClientMutualTLS`, `TestTeamProfileRefusesLocalSocket`, `TestDoctorTeamProfileFailsOnSocket`, `TestServeAndWorkerRefuseSocketInTeamProfile`; `TestDockerLabHostMutualTLS` (docker, dind lab host) | the worker's client certificate is root-equivalent on the lab host (rootful engine), so the lab host must stay dedicated and rebuildable; the worker also holds the metadata DSN, object-store keys and signing key; the reference link from lab host to PostgreSQL and MinIO is plaintext (private network or tunnel required); no two-host installation observed yet |
| T17 | Secret leakage through command lines and logs; stale or never-rotated secrets | CLI, server logs, signing key, webhooks, tokens | every secret loadable from a mounted file (`*_FILE`, Helm Secret mounts, External Secrets Operator and CSI examples); `--token` deprecated in favour of `--token-file`/`ROLLOUTLAB_TOKEN_FILE`; the bootstrap token is no longer printed, only its 0600 path; signing key ring (`keys rotate`: new key signs, retired keys keep verifying, a mounted key is never created and must not be readable by other users); webhook secret rotation with a bounded grace window of two valid secrets; service token rotation with a bounded grace window | RL-FR-27, RL-FR-28, RL-FR-01: `TestRotateSigningKeyKeepsOldBundlesVerifying`, `TestKeyRingRefusals`, `TestMountedSignerPermissions`, `TestKeysRotateAndList`, `TestWebhookSecretsGraceWindow`, `TestWebhookAcceptsPreviousSecretDuringRotation`, `TestServiceTokenRotation`, `TestTokenRotationAPI`, `TestRemoteTokenFromFileAndRotate`, `test_unreadable_secret_file_fails_without_value` | user (global) tokens other than the bootstrap token are not rotated in place (revoke and re-issue); secrets read at start-up need a restart after rotation; the --token flag still works (deprecated) for compatibility |

## Verdict integrity

A security-relevant property in its own right: `UNKNOWN`, `INCONCLUSIVE`, `NO_TESTED_PLAN`,
`MODEL_ONLY` and infrastructure errors never map to a passing gate (`TestGateNeverPassesUnknown`,
`TestAdvisoryNeverReportsPass`, web `never calls a result safe`). The CLI gate is never weaker
than the gate recorded with the campaign's own policy, and no CLI flag can accept forward-only
risk or turn `UNSAFE`/`UNKNOWN` recovery into a pass (`TestDecideGateNeverWeakerThanStoredPolicy`,
`TestGateForwardOnlyFlagRejected`). In bundle mode the gate requires `--expect-spec-digest`, so a
trusted passing bundle of another release cannot pass (`TestGateBundleBindsScopeAndStoredPolicy`);
it does not compare the other `Manifest.Scope` fields. Unmodelled lab components and inventory
gaps turn a lab pass into `INCONCLUSIVE` (`TestUnmodeledComponentBlocksTestedPass`), and the
RehearsalRun operator never reports exit 0 without a complete passing gate
(`TestReconcileNoGateDecisionNeverExitsZero`).
