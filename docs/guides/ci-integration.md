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
`read,start` scopes (`rolloutlab token create --project p --name ci`).

## Report

`rolloutlab report <campaign>` renders Markdown for a PR comment: verdict, gate, candidate matrix,
first failure of the PR order, recovery boundary and the coverage statement.
