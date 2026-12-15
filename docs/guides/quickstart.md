# Quick start

This walks through the fictional warehouse release: `orders.status` becomes
`orders.shipping_status` through expand → deploy → backfill → contract, while the pull request
proposes running all migrations first.

## 1. Install

Either build the image (`just images`) or the binaries (`just build`; put `bin/` on your `PATH`).
The lab needs a local Docker engine. The lab worker must run **inside a container** so it can join
the internal lab networks; when it cannot, campaigns degrade to `MODEL_ONLY` and say why.
`scripts/rolloutlab-docker.sh <command>` runs the CLI inside the image with the Docker socket.

```bash
rolloutlab doctor --require-lab   # data dir, planner, lab runtime, metadata store (exit 5 if no lab is reachable)
```

## 2. Create the project

```bash
rolloutlab init warehouse                 # copies the embedded reference project
docker build -t rolloutlab-example/warehouse-api:v1 warehouse/app/v1
docker build -t rolloutlab-example/warehouse-api:v2 warehouse/app/v2
docker pull postgres:17.6-bookworm        # the lab database image is declared too; pin needs it locally
rolloutlab release pin --dir warehouse    # records image digests in rolloutlab.lock.json
rolloutlab release inspect --dir warehouse --spec release.yaml
```

`inspect` shows services, migrations and their structural effects, the inventory's `UNKNOWN`
facts and everything that still needs approval.

## 3. Plan (model only)

```bash
rolloutlab plan --dir warehouse --spec release.yaml --approve
```

The planner explores the bounded state space and reports `MODEL_CANDIDATES` with the safe order,
a minimal counterexample for the PR order and the model recovery boundary. A model-only campaign
ends `MODEL_ONLY`: the strict gate exits `4` (inconclusive/untested), never `0`.

## 4. Rehearse in the lab

```bash
rolloutlab rehearse --dir warehouse --spec release.yaml --approve
```

`--approve` records *you* as the reviewer of every digest-bound input (recipes, contracts,
invariants, workload, policy). Without it the campaign waits in `WAITING_APPROVAL`; approve later
with `rolloutlab approve <campaign>`. The lab starts the old and new API versions and PostgreSQL on
an internal network, runs the typed workload against each version, executes the migrations and
backfill step by step, checks invariants at every checkpoint and tries recovery at the declared
checkpoints.

Expected result: the planned candidate is `TESTED_PASS` (two matching runs), the PR order is
`OBSERVED_UNSAFE` after step 3 and serves as the detected negative control.

## 5. Inspect, export, replay, gate

```bash
rolloutlab matrix <campaign>
rolloutlab recover-check <campaign> --checkpoint 2   # recovery verdict after step 2
rolloutlab recovery-trials <campaign> <candidate> --checkpoint 1   # test recovery at another checkpoint now
rolloutlab export <campaign> -f plan.zip          # signed Rollout Plan Bundle
rolloutlab inspect plan.zip                       # verifies the signature first
rolloutlab replay plan.zip                        # fresh lab replay, no model involved
rolloutlab gate <campaign> --policy strict; echo $?
```

## 6. Serve the API, UI and MCP

```bash
rolloutlab serve                                   # http://127.0.0.1:8480, prints a bootstrap token file
cd apps/web && ROLLOUTLAB_API_URL=http://127.0.0.1:8480 npm run dev   # http://localhost:3000
```

Sign in to the UI with a token. MCP clients can use `rolloutlab mcp` (stdio) or `/mcp`.

While `serve` (or `mcp`, or `worker`) runs on a data dir without PostgreSQL, other local commands
on the same data dir fail with `CONFLICT` "data dir ... is in use by another rolloutlab process".
Only `status`, `matrix`, `gate`, `recover-check`, `recovery-trials` (starts them), `report`, `cancel`, `export` and `token` can be sent to the
running server, for example
`rolloutlab --server http://127.0.0.1:8480 --token "$(cat ~/.rolloutlab/bootstrap-token)" status <campaign>`.
The token is the bootstrap admin token that the first `serve` prints once and stores 0600 in
`$ROLLOUTLAB_HOME/bootstrap-token` (default `~/.rolloutlab/bootstrap-token`), or a token created
with `token create --server ...`; `--token` defaults to `$ROLLOUTLAB_TOKEN`. A token created
without `--server` lives only in the local data dir and the server rejects it. `plan`, `rehearse`,
`approve`, `release pin`/`inspect`, `replay` and `inspect` ignore `--server` and always
open the local data dir: while the server runs, use the web UI, the REST API (`/v1/...`) or the
SDK for them, stop the server first, or give them a separate `ROLLOUTLAB_HOME` (or PostgreSQL).
Interrupting a local `plan`/`rehearse` (Ctrl-C or `--timeout`) cancels the campaign and removes its
lab containers and networks.
