# Deployment profiles

RolloutLab is a lab: every profile keeps the lab away from production credentials and networks.

## Personal: single binary

`rolloutlab serve` with the default memory store (`$ROLLOUTLAB_HOME/state.json`) and the local
CAS. Loopback only unless TLS (`--tls-cert/--tls-key`) or `--plaintext-behind-proxy`.

## Personal / small team: Compose

```bash
scripts/compose-init.sh          # generates secrets, builds and starts the stack
```

Services: PostgreSQL 17 metadata (secrets from files), the control plane with an in-process lab
worker (Docker socket — root-equivalent, trusted repositories only), and the web UI. Ports bind to
`127.0.0.1`. Registries are mounted read-write from `deploy/compose/registries`.

## Team: Helm

```bash
kubectl create secret generic rolloutlab-metadata --from-literal=DATABASE_URL=postgresql://...
helm upgrade --install rolloutlab deploy/helm/rolloutlab -n rolloutlab --create-namespace
```

* API (with PDB and default-deny NetworkPolicy), workers, web, optional RehearsalRun operator with a
  namespaced Role (RehearsalRuns read, status patch only).
* Workers run **model-only** in the cluster unless `worker.labMode=dedicated-runner` and a dedicated,
  isolated runner node pool is configured. Labs never run on control-plane nodes or with cluster
  credentials.
* Multiple API/worker pods on different nodes need a `ReadWriteMany` volume
  (`persistence.accessMode`) for the shared CAS and signing key.
* OIDC: `api.oidc.issuer`, `api.oidc.clientId`.

## Local Kubernetes: kind

`deploy/kind/up.sh` creates `kind-rolloutlab`, loads the images and installs the chart with the
operator. Only contexts named `kind-rolloutlab*` are accepted as lab contexts.

## Configuration

| Variable | Meaning |
|---|---|
| `ROLLOUTLAB_HOME` | data dir (state, CAS, signing key, plugins, bootstrap token) |
| `ROLLOUTLAB_DATABASE_URL` / `_FILE` | PostgreSQL metadata DSN (file variant for mounted secrets) |
| `ROLLOUTLAB_REGISTRY_ROOTS` | colon-separated directories projects may import from |
| `ROLLOUTLAB_PLANNER` | path to `rolloutlab-planner` |
| `ROLLOUTLAB_TRUSTED_KEYS` | additional bundle signer public keys |
| `ROLLOUTLAB_NO_LAB` | `1` = model-only |
| `ROLLOUTLAB_OIDC_ISSUER`, `ROLLOUTLAB_OIDC_CLIENT_ID` | OIDC sign-in |
| `ROLLOUTLAB_SERVER`, `ROLLOUTLAB_TOKEN` / `_FILE` | remote CLI and operator |
| `ROLLOUTLAB_WEBHOOK_SECRET_*` | webhook secrets referenced by integrations |
