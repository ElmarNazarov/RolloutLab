# CI integration

Two supported patterns, both with the strict gate (exit `0` only for `TESTED_PASS` under policy;
`2` policy/approval, `3` unsafe, `4` inconclusive, `5` infrastructure, `130` cancelled).

## 1. Webhooks (server-driven)

Register an integration (project admin): `POST /v1/projects/{p}/integrations` with
`provider: github|gitlab`, `repo` (owner/name), `spec`, `mode: full|model` and
`secretEnv: ROLLOUTLAB_WEBHOOK_SECRET_<NAME>`.
Point the repository webhook at `/v1/webhooks/{project}/{integration}`. Signatures (GitHub HMAC,
GitLab token) are verified, deliveries are de-duplicated, the repository must match, and the
campaign starts with an idempotency key. Webhooks can never approve anything.

## 2. CI job polling the API

`.github/workflows/rolloutlab-gate.example.yml` with `sdk/python/examples/ci_gate.py`: create the
release, start the campaign, wait, print the matrix and exit with the gate. The token needs only
`read,start` scopes. Create it **on the server** (a project admin):

```bash
rolloutlab --server https://rolloutlab.example --token "$ADMIN_TOKEN" --project p token create --name ci
# equivalent: POST /v1/projects/p/tokens  {"name":"ci","scopes":["read","start"],"ttlSeconds":2592000}
```

Without `--server`, `token create` writes to the local data dir, and that token is not accepted by
a Compose or Helm server. List and revoke CI tokens the same way:
`rolloutlab --server ... --project p token list` (never prints secrets) and
`token revoke <principal-id>` (idempotent; `DELETE /v1/projects/p/tokens/{principal}`). The CLI reads the token from `--token` or `ROLLOUTLAB_TOKEN` (not
`ROLLOUTLAB_TOKEN_FILE`, which only the operator reads).

## Gate semantics

`rolloutlab gate <campaign>` decides from the gate the engine recorded with the **campaign's own
policy** (e.g. `recovery.requireRestoreTested`) and never relaxes it. On top of that, a floor no
policy can lower: the verdict must be `TESTED_PASS`, and `UNSAFE` or `UNKNOWN` recovery never
passes. Forward-only risk is honoured only when it was accepted inside RolloutLab under policy
(`recovery.allowForwardOnly`); there is no CLI flag for it (`--forward-only-approved` was removed
and now exits 2).

`rolloutlab gate --bundle plan.zip --expect-spec-digest sha256:...` decides from a signed, trusted
bundle. `--expect-spec-digest` is required in bundle mode (otherwise exit 2, `INVALID_EVIDENCE`), so
an old passing bundle from another release cannot pass; `--project p` additionally checks the
manifest's project. The gate recorded in the bundle's signed `result.json` is honoured the same way.
The bundle gate binds `releaseSpecDigest` and the project only; it does **not** compare the other
`Manifest.Scope` fields, so check those yourself if your pipeline depends on them. A revoked bundle is never served (`409 CONFLICT` with
`fields.revoked` carrying the reason).

### Forward-only and strict policies

* Forward-only (no tested rollback) passes only when the policy sets
  `recovery.allowForwardOnly: true` **and** a human approval bound to the release spec digest
  accepts the forward-only risk. Forward-only never waives `UNKNOWN` or `UNSAFE`.
* A strict policy may not set `gate.unknownIsFailure: false` (`POLICY_DENIED`); `UNKNOWN` always
  blocks the strict gate.
* The policy file comes from the registry snapshot, which a pull request can edit, so the policy
  is an approvable resource (`policy:<id>`, bound to the policy file digest; listed by
  `release validate`). Until a human approves that digest the policy applies with the builtin
  policy as its floor: it can tighten the rules but never relax strict mode, `unknownIsFailure`,
  `requireRollbackTested`, `requireRestoreTested`, `allowForwardOnly` or the builtin required
  approval classes, and limits keep the smaller value. After approval it applies as written.
  Add `policy` to `requiredApprovals` to make campaigns wait for the policy approval. The
  `rolloutlab gate` CLI keeps the builtin rollback-tested floor in any case; forward-only still
  needs its own digest-bound approval.

### Verdict and recovery semantics

* Unmodelled lab components and inventory gaps (for example a source file over the 64 MiB analysis cap, which is
  digested but not analysed) are listed in `result.coverage.gaps` (`kind: unmodeledLabComponent`
  or `unmodeledInventory`, detail starting `UNKNOWN: `) and turn a lab pass into `INCONCLUSIVE`
  (exit 4).
* If no plan candidate survives although the goal is reachable, the planner reports
  `INCONCLUSIVE` with the coverage gap `enumerationIncomplete` (subject `candidates`).
* Recovery is judged on the recovery window only. A window that is sparse (too few samples) is
  extended by up to 3 deterministic rounds; every applicable invariant must be evaluated and pass,
  otherwise the recovery is `INCONCLUSIVE`.
* A destructive or unparsed down script is never `ROLLBACK_TESTED` (the `reverse` trial is
  `INCONCLUSIVE`).
* Infrastructure errors inside a trial make it `INCONCLUSIVE`; a recovered replica that stays
  unhealthy (90 s) is `FAIL`.
* `UNSAFE` can come from a model refutation combined with no tested recovery.
* Health paths must be absolute paths on the instance (no scheme, host, userinfo, backslash or
  whitespace; at most 256 characters); lab HTTP clients never follow redirects.
* In strict mode (the default) the RehearsalRun operator never reports exit `0` without a
  complete passing gate decision: a missing or incomplete gate gives `4`, `POLICY_DENIED` `2`,
  `FAILED`/`INFRA_ERROR` `5`. A RehearsalRun with `policy: advisory` always reports
  `gateExitCode: 0`, also for a failing or missing gate; check `gatePassed`, which is `true` only
  when the campaign completed with verdict `TESTED_PASS` and a passing stored gate.
* The same strict reading applies on every surface: REST `/results` and `/gate` (which also returns
  `state`, `passed` and `exitCode`), `rolloutlab gate`, `report` and `status`, MCP
  `get_run_status` (`gate_passed`) and `export_verified_plan` (`verified`), the operator and the web
  UI. A stored passing gate counts only for a `COMPLETED` campaign with verdict `TESTED_PASS`; read
  during `PACKAGING` or after a cancel, failure or requeue it is reported as blocking. An advisory
  failure maps to the exit code of its strict outcome everywhere (`ADVISORY_OBSERVED_UNSAFE` is `3`).
* Retrying or resuming a replay campaign re-checks its bundle signer against the engine's own key
  and `ROLLOUTLAB_TRUSTED_KEYS`; a bundle signed by any other key is refused (`POLICY_DENIED`).
* `rolloutlab gate` keeps the builtin rollback-tested requirement as a floor even when the
  registry policy sets `recovery.requireRollbackTested: false`; only a forward-only approval
  recorded in the local data dir (policy `allowForwardOnly` plus a digest-bound approval) waives
  it, never in `--bundle` or `--server` mode.

## Report

`rolloutlab report <campaign>` renders Markdown for a PR comment: verdict, gate, candidate matrix,
first failure of the PR order, recovery boundary and the coverage statement.
