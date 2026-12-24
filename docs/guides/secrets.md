# Secrets: loading, secret managers and rotation

Master §17.3: secrets live in an approved secret manager, never in environment dumps, command
lines or logs, and they are rotated. This guide lists every secret RolloutLab reads, how to supply
it from a file (Docker secret, Kubernetes Secret, External Secrets Operator, CSI secret store) and
how to rotate it.

## Inventory

| Secret | Read from (preferred first) | Never | Rotation |
|---|---|---|---|
| Metadata DSN (PostgreSQL) | `ROLLOUTLAB_DATABASE_URL_FILE`, `ROLLOUTLAB_DATABASE_URL` | logged (errors name the variable and file) | change the role password, update the secret, restart API and workers |
| Bundle signing key | `ROLLOUTLAB_SIGNING_KEY_FILE` (mounted, never created), else `<data dir>/signing.key` (0600, created on first start) | printed by any command | `rolloutlab keys rotate` (data dir) or the secret manager plus `signing.retired` |
| Retired signing keys (public) | `ROLLOUTLAB_SIGNING_RETIRED_KEYS_FILE`, else `<data dir>/signing.retired` | — | append on rotation; remove a line to stop trusting a key |
| Bootstrap admin token | `<data dir>/bootstrap-token` (0600) | logged: `serve` prints only the file path | revoke it (`token revoke --user`); the next start writes a new one |
| API tokens (CLI remote mode) | `--token-file`, `ROLLOUTLAB_TOKEN_FILE`, `ROLLOUTLAB_TOKEN` | `--token` on the command line is deprecated (visible in the process list) | `rolloutlab token rotate` |
| Operator token | `ROLLOUTLAB_TOKEN_FILE` (Helm `operator.tokenSecret`) | — | `token rotate`, update the Secret, restart the operator |
| Webhook secrets | `<NAME>_FILE`, `<NAME>` (NAME = the integration's `secretEnv`) | stored in the database (only the variable name is) | grace window: `<NAME>_PREVIOUS[_FILE]` until `<NAME>_PREVIOUS_UNTIL` |
| S3 CAS and WAL archive keys | `ROLLOUTLAB_CAS_S3_{ACCESS,SECRET}_KEY_FILE`, `ROLLOUTLAB_PITR_S3_…_FILE` | logged | new object-store user or key, update the secret, restart |
| Lab host mTLS (team profile) | `ROLLOUTLAB_LAB_TLS_{CA,CERT,KEY}_FILE` or `DOCKER_CERT_PATH` | — | `scripts/labhost/gen-certs.sh`, replace both sides ([lab-host.md](lab-host.md)) |
| TLS server key (API) | `serve --tls-key <file>` (a path, not the key) | — | replace the Secret (cert-manager) and restart |
| AI provider key (optional) | `ROLLOUTLAB_AI_API_KEY_FILE`, `ROLLOUTLAB_AI_API_KEY` | sent to anything but the configured provider; the default provider is `off` | rotate at the provider, update the secret |
| OIDC | public client: issuer and client id only, no client secret | — | — |

Every `*_FILE` variable that is set but cannot be read is an error that names the variable and
the file, never a silent fallback to another source. Webhook secrets and their `_FILE` mounts are re-read on every delivery, so a secret
manager that updates the mounted file in place (Kubernetes Secret volumes, CSI) rotates them without
a restart; the other secrets are read at start-up.

## Docker Compose

File secrets are bind-mounted with their host permissions (deploy/compose/secrets/README.md). Most
are 0644 because the containers run as other uids; the signing key, when shared as a file
(`compose.labhost.yaml`), must be owned by uid 10001 with mode 0400 because RolloutLab refuses a
mounted key that other users can read.

## Kubernetes (Helm)

The chart mounts every secret as a file. Values (`deploy/helm/rolloutlab/values.yaml`):

```yaml
api:
  databaseSecret: rolloutlab-metadata      # key DATABASE_URL
secrets:
  signingKey:
    secretName: rolloutlab-signing-key     # key signing.key, mounted 0440, pod fsGroup 10001
    retiredKeysConfigMap: ""               # key signing.retired
  webhooks:
    - env: ROLLOUTLAB_WEBHOOK_SECRET_GITHUB
      secretName: rolloutlab-webhook-github
      key: current
  csi:
    secretProviderClass: ""
operator:
  tokenSecret: rolloutlab-operator-token   # key token
```

* **External Secrets Operator**: `deploy/helm/rolloutlab/examples/external-secrets.yaml` creates those
  Secrets from a `ClusterSecretStore`; install with `-f examples/values-secrets.yaml`.
* **Secrets Store CSI driver**: `deploy/helm/rolloutlab/examples/csi-secret-store.yaml` is a
  `SecretProviderClass` whose `secretObjects` sync into the same Secrets; set
  `secrets.csi.secretProviderClass` so the API and worker pods mount it (the mount triggers the sync).

The examples are not rendered by the chart and make no network call by themselves; they need the
operator or driver in your cluster. With `secrets.signingKey.secretName` the pods get
`fsGroup: 10001`; do not combine it with a data volume that still holds an older `signing.key`
you rely on (fsGroup adds group bits, and a data-dir key must be owner-only).

## Rotation procedures

### Bundle signing key

Data-dir key (personal profile, single-host team profile):

```bash
rolloutlab keys list                # active key and retired keys
rolloutlab keys rotate              # retire the active key, create a new one (0600)
# restart serve and workers: they sign with the key they loaded at start
```

`keys rotate` appends the old public key to `signing.retired` and atomically replaces
`signing.key`. Bundles signed by any retired key stay trusted for inspect, replay and gate; new
bundles are signed by the new key. Give verifiers on other machines the new key
(`ROLLOUTLAB_TRUSTED_KEYS`, full fingerprint from `keys list`). After a key compromise: rotate,
remove the compromised key's line from `signing.retired` (its bundles are no longer trusted) and
revoke the bundles it signed.

Secret-manager key (`ROLLOUTLAB_SIGNING_KEY_FILE`): `keys rotate` refuses and points here.
Write the new seed (`openssl rand -hex 32`) to the secret manager, add the old key's line
(`rolloutlab keys list -o json` shows its key id and public key) to the retired-keys file or
ConfigMap as `<key id> <base64 public key> <RFC 3339 time>`, then restart the pods.

### Webhook secrets (grace window)

1. Generate a new secret and keep the old one as previous:
   `NAME_FILE=/secrets/new`, `NAME_PREVIOUS_FILE=/secrets/old`,
   `NAME_PREVIOUS_UNTIL=2027-01-15T00:00:00Z` (Helm: `previousKey`, `previousUntil`).
2. Change the secret at GitHub or GitLab. Until `NAME_PREVIOUS_UNTIL` both secrets verify incoming
   deliveries; outgoing notifications are signed with the new one.
3. After the window remove the previous secret. A previous secret without an end, or with an end
   more than 30 days ahead, is refused (deliveries answer 500 and the API logs why).

### API tokens

```bash
rolloutlab token rotate --project p <principal-id> --grace 1h     # local data dir
rolloutlab --server https://rl.example --token-file ~/.rl-token token rotate --project p <principal-id>
```

The new token keeps the name, scopes and lifetime and is shown once
(`POST /v1/projects/{p}/tokens/{principal}/rotate`). Without `--grace` the old token is revoked at
once; with it, it expires at the end of the window (at most 7 days, never later than its own
expiry). `token revoke` ends a token immediately, including open event streams and downloads.

### Everything else

Database password, object-store keys and lab-host certificates: create the new credential, update
the secret, restart the processes that read it, then retire the old credential. The operations
runbook (docs/guides/operations.md) lists the restore check to run afterwards.
