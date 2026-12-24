# Team profile: labs on a dedicated lab host (no Docker socket)

Master §17.3 allows the Docker socket only in the local personal profile: whoever holds the socket
is root on that host. In the team profile RolloutLab never mounts a socket. Labs run on a
**dedicated Linux lab host**; the RolloutLab worker runs on that host as an ordinary container and
drives the host's Docker Engine over **tcp with mutual TLS**. The control plane (API, web UI,
PostgreSQL, object store) runs elsewhere and has no lab runtime at all.

```
control host                         lab host (dedicated, nothing else runs here)
+----------------------------+       +-------------------------------------------+
| serve --worker=false       | 5432  | worker container (no socket)              |
| ROLLOUTLAB_NO_LAB=1        | 9000  |   DOCKER_HOST=tcp://labhost:2376 (mTLS)   |
| PostgreSQL, MinIO, web UI  |<------|        |                                  |
+----------------------------+private|        v                                  |
                              network| dockerd --tlsverify :2376 (rootful or     |
                                     |   rootless) -> internal lab networks      |
                                     +-------------------------------------------+
```

Why the worker sits on the lab host: lab networks are Docker `internal` networks without published
ports; traffic and oracle queries come from a container attached to them (ADR 0002). A worker on
another machine could not reach a lab without publishing lab ports, which the lab forbids. The
Helm chart therefore has no docker lab mode; in Kubernetes use `worker.labMode: kube` with
dedicated lab nodes instead.

## What RolloutLab enforces

| Setting | Personal profile (default) | Team profile (`ROLLOUTLAB_PROFILE=team`) |
|---|---|---|
| `DOCKER_HOST=unix://…`, unset (default socket) | allowed | refused: `UNSUPPORTED` "the local Docker socket is for the personal profile only" |
| a socket mounted at `/var/run/docker.sock` or `/run/docker.sock` | allowed | refused in every role, also on a model-only control plane |
| `DOCKER_HOST=tcp://…` without `DOCKER_TLS_VERIFY=1` and a client certificate | refused | refused |
| `DOCKER_HOST=tcp://host:2376` with mutual TLS | allowed | allowed |
| `ROLLOUTLAB_LAB_RUNTIME` (runtime plugin, local socket) | allowed | refused |

In the team profile `serve` and `worker` exit with code 4 (`UNSUPPORTED`) before binding a port or
claiming a campaign. `rolloutlab doctor` shows the `profile` and `lab-transport` checks (for example
`tcp+mTLS labhost:2376 (rootless engine 28.5.1)`); the transport check is fatal in the team profile
and with `--require-lab`.

TLS settings are read only from the server environment:

| Variable | Meaning |
|---|---|
| `ROLLOUTLAB_PROFILE` | `personal` (default) or `team` |
| `DOCKER_HOST` | `tcp://labhost:2376` (port 2376 when omitted) |
| `DOCKER_TLS_VERIFY` | `1`: verify the engine certificate; required for tcp |
| `DOCKER_CERT_PATH` | directory with `ca.pem`, `cert.pem`, `key.pem` |
| `ROLLOUTLAB_LAB_TLS_CA_FILE`, `_CERT_FILE`, `_KEY_FILE` | individual files (Docker or Kubernetes secret mounts); override `DOCKER_CERT_PATH` |

The worker uses TLS 1.2 or later, verifies the engine certificate against the lab CA and its host
name (`labhost` by default), and presents its client certificate. Unreadable or malformed files fail
with the file name, never their content.

## 1. Prepare the lab host

* A Linux machine (VM or bare metal) used **only** for labs: no other workloads, no other users'
  containers, no production network access. Treat it as disposable: rebuild it from its image
  rather than repairing it. Docker Engine 25 or later (Engine API 1.44).
* Lab images must be present on the lab host (`docker build`/`docker pull` there, or `docker save`
  | `docker load`); the lab never pulls during a rehearsal.

## 2. Certificates

On an administrator machine (not on the lab host):

```bash
scripts/labhost/gen-certs.sh ./labhost-tls DNS:lab1.internal IP:10.0.0.20
```

It writes a lab CA, the engine's server certificate (SANs `labhost` plus the names you give) and the
worker's client certificate. Keep `ca-key.pem` offline. Rotate by generating a new set and replacing
both sides (`DAYS` sets the validity, default 365 days).

## 3. Docker Engine with TLS (rootful)

Copy `labhost-tls/server/*` to `/etc/docker/tls/` (`chmod 600 server-key.pem`) and configure
`/etc/docker/daemon.json`:

```json
{
  "hosts": ["unix:///var/run/docker.sock", "tcp://0.0.0.0:2376"],
  "tls": true,
  "tlsverify": true,
  "tlscacert": "/etc/docker/tls/ca.pem",
  "tlscert": "/etc/docker/tls/server-cert.pem",
  "tlskey": "/etc/docker/tls/server-key.pem"
}
```

On systemd hosts remove the `-H fd://` flag, which conflicts with `hosts`:

```bash
sudo mkdir -p /etc/systemd/system/docker.service.d
printf '[Service]\nExecStart=\nExecStart=/usr/bin/dockerd\n' | sudo tee /etc/systemd/system/docker.service.d/override.conf
sudo systemctl daemon-reload && sudo systemctl restart docker
```

The local socket stays for the host administrator only; no container mounts it.

### Rootless option

Rootless Docker keeps a container escape from becoming root on the host. Install it for a dedicated
unprivileged user (`dockerd-rootless-setuptool.sh install`), then expose the API with TLS through
RootlessKit:

```bash
DOCKERD_ROOTLESS_ROOTLESSKIT_FLAGS="-p 0.0.0.0:2376:2376/tcp" \
  dockerd-rootless.sh -H tcp://0.0.0.0:2376 --tlsverify \
  --tlscacert=$HOME/.docker/tls/ca.pem --tlscert=$HOME/.docker/tls/server-cert.pem --tlskey=$HOME/.docker/tls/server-key.pem
```

(or put the same flags into the user's `docker.service` drop-in). In rootless mode the host gateway
may not reach the RootlessKit port: start the worker with `ROLLOUTLAB_LABHOST_ADDR=<the host's LAN
address>` and include that address in the server certificate (`IP:…`). `rolloutlab doctor` reports
`rootless engine` when the engine runs rootless. Rootless Docker applies the lab's CPU and memory
limits only with cgroup v2 and systemd delegation (see Docker's rootless documentation); without
them the limits are ignored by the engine.

## 4. Firewall

Mutual TLS already refuses clients without a certificate from the lab CA; the firewall also keeps
the port away from lab containers and from the rest of the network. Lab containers sit on internal
bridges whose gateway is the host, so restrict port 2376 to the worker's network and the
administrators' addresses:

```bash
WORKER_NET=$(docker network inspect rolloutlab-labhost_default -f '{{(index .IPAM.Config 0).Subnet}}')
sudo iptables -I INPUT -p tcp --dport 2376 -s "$WORKER_NET" -j ACCEPT
sudo iptables -I INPUT -p tcp --dport 2376 -s 10.0.0.5/32 -j ACCEPT      # admin workstation
sudo iptables -A INPUT -p tcp --dport 2376 -j DROP
```

(Create the worker's network first with `docker compose -f compose.labhost-worker.yaml create`.)
Allow the lab host to reach only the control host's PostgreSQL (5432) and object store (9000), plus
DNS; labs themselves have no egress (internal networks).

## 5. Control host

```bash
scripts/compose-init.sh --team                       # secrets, MinIO and PITR overlay
openssl rand -hex 32 > deploy/compose/secrets/signing_key
sudo chown 10001 deploy/compose/secrets/signing_key && sudo chmod 400 deploy/compose/secrets/signing_key
ROLLOUTLAB_CONTROL_ADDR=10.0.0.10 docker compose -f deploy/compose/compose.yaml \
  -f deploy/compose/compose.team.yaml -f deploy/compose/compose.labhost.yaml up -d --build
```

`compose.labhost.yaml` removes the socket mount and the docker group, runs the API without an
in-process worker and with `ROLLOUTLAB_NO_LAB=1` and `ROLLOUTLAB_PROFILE=team`, shares the bundle
signing key as a file secret, and publishes PostgreSQL and MinIO on `ROLLOUTLAB_CONTROL_ADDR` only.
That link is plaintext in this reference profile: keep both hosts on a private network or put a
WireGuard tunnel between them, and give the worker its own PostgreSQL role and object-store user
on shared infrastructure.

## 6. Worker on the lab host

Copy `deploy/compose/compose.labhost-worker.yaml` to the lab host and next to it:

```bash
mkdir -p secrets/labhost registries
cp labhost-tls/client/{ca,cert,key}.pem secrets/labhost/
printf 'postgresql://rolloutlab:%s@10.0.0.10:5432/rolloutlab?sslmode=disable' "$METADATA_PASSWORD" > secrets/metadata_dsn
# cas_access_key, cas_secret_key and signing_key: the same values as on the control host
sudo chown 10001 secrets/labhost/key.pem secrets/metadata_dsn secrets/cas_* secrets/signing_key
sudo chmod 400 secrets/labhost/key.pem secrets/metadata_dsn secrets/cas_* secrets/signing_key
ROLLOUTLAB_CONTROL_ADDR=10.0.0.10 docker compose -f compose.labhost-worker.yaml up -d
docker compose -f compose.labhost-worker.yaml exec worker rolloutlab doctor --require-lab
```

`doctor` must show `[ok] profile team`, `[ok] lab-transport tcp+mTLS labhost:2376 (...)` and
`[ok] lab-runtime docker runtime reachable`. The administrator runs `docker compose` on the lab
host itself; the worker container has no socket and talks to the engine only through mTLS.

## Residual risks

* The worker holds the client certificate, which is root-equivalent **on the lab host** (rootful
  engine) or equivalent to the lab user (rootless). A compromised worker owns the lab host, not the
  control plane; keep the lab host dedicated and rebuildable.
* The worker also holds the metadata DSN, the object-store credentials and the signing key, so it
  can write campaigns and sign bundles. Labs never receive them (guests get only lab-generated
  credentials).
* The reference link to PostgreSQL and MinIO is plaintext; use a private network or a tunnel.
* This profile has unit-level evidence (configuration refusals, an mTLS client test) and an
  integration test against a `docker:dind` TLS lab host (`TestDockerLabHostMutualTLS`, run with
  `ROLLOUTLAB_TEST_DOCKER=1`); a two-host installation has not yet been observed end to end.
