# Quick start

This walks through the fictional warehouse release: `orders.status` becomes
`orders.shipping_status` through expand → deploy → backfill → contract, while the pull request
proposes running all migrations first.

The CI job [`install-from-docs`](../../.github/workflows/install-from-docs.yml) runs every command
block of sections 1 to 5, in order, on a fresh GitHub-hosted runner against the published release,
and checks the verdicts and exit codes stated here.

## 1. Install

The lab needs a local Docker engine. The lab worker must run **inside a container** so it can join
the internal lab networks; when it cannot, campaigns degrade to `MODEL_ONLY` and say why.

The simplest way is the signed release image, with `rolloutlab` defined as a shell function that
runs it with the Docker socket, a named volume for its data and the current directory as `/work`.
To check the image signature first, follow [Install from a release](install.md) and use the digest
you verified as `IMAGE`.

<!-- ci:run expect="[ok  ] lab-runtime" -->
```bash
VERSION=0.1.2
IMAGE="ghcr.io/elmarnazarov/rolloutlab:$VERSION"
docker pull "$IMAGE"
rolloutlab() {
  docker run --rm --user 0 -v /var/run/docker.sock:/var/run/docker.sock \
    -v rolloutlab-quickstart:/var/lib/rolloutlab -v "$PWD:/work" -w /work "$IMAGE" "$@"
}
rolloutlab doctor --require-lab   # data dir, planner, lab runtime, metadata store (exit 5 if no lab is reachable)
```

Mounting the Docker socket is equivalent to root on that host: use it only on your own machine with
repositories you trust. From a source checkout you can instead build the image (`just images`) and
use `scripts/rolloutlab-docker.sh <command>`, or build the binaries (`just build`; put `bin/` on
your `PATH`).

## 2. Create the project

<!-- ci:run -->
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

<!-- ci:run exit=4 expect="MODEL_ONLY" -->
```bash
rolloutlab plan --dir warehouse --spec release.yaml --approve
```

The planner explores the bounded state space and reports `MODEL_CANDIDATES` with the safe order,
a minimal counterexample for the PR order and the model recovery boundary. A model-only campaign
ends `MODEL_ONLY`: the strict gate exits `4` (inconclusive/untested), never `0`, and so does
`plan`.

## 4. Approve and rehearse in the lab

<!-- ci:run expect="Verdict TESTED_PASS" expect="OBSERVED_UNSAFE" -->
```bash
rolloutlab rehearse --dir warehouse --spec release.yaml --approve | tee rehearse.txt
CAMPAIGN="$(awk '/^Campaign /{print $2; exit}' rehearse.txt)"
CANDIDATE="$(awk '$2 == "*" {print $1; exit}' rehearse.txt)"
```

`--approve` records *you* as the reviewer of every digest-bound input (recipes, contracts,
invariants, workload, policy). Without it the campaign waits in `WAITING_APPROVAL` and the command
exits `2`; approve later with `rolloutlab approve <campaign> --all`. The lab starts the old and new
API versions and PostgreSQL on an internal network, runs the typed workload against each version,
executes the migrations and backfill step by step, checks invariants at every checkpoint and tries
recovery at the declared checkpoints. The first output line names the campaign, and the
candidate marked `*` in the matrix is the one that earned the verdict; the next steps use both.

Expected result: the planned candidate is `TESTED_PASS` (two matching runs), the PR order is
`OBSERVED_UNSAFE` after step 3 and serves as the detected negative control. `rehearse` exits `0`
only for that tested pass under the policy.

## 5. Inspect, export, replay, gate

<!-- ci:run expect="ROLLBACK_TESTED" -->
```bash
rolloutlab matrix "$CAMPAIGN"
rolloutlab recover-check "$CAMPAIGN" --checkpoint 2   # recovery verdict after step 2
```

<!-- ci:run -->
```bash
rolloutlab recovery-trials "$CAMPAIGN" "$CANDIDATE" --checkpoint 1   # test recovery at another checkpoint now
```

`recover-check` and `recovery-trials` exit `0` when every asked checkpoint was tested, `3` when a
recovery is `UNSAFE` and `4` when it is `UNKNOWN` or untested. Recovery trials never produce a
passing rollout gate.

<!-- ci:run expect="valid: true  trusted: true" expect="replay matches: true" expect="gate PASS (strict)" -->
```bash
rolloutlab export "$CAMPAIGN" -f plan.zip          # signed Rollout Plan Bundle
rolloutlab inspect plan.zip                       # verifies the signature first
rolloutlab replay plan.zip --approve              # fresh lab replay, no model involved
rolloutlab gate "$CAMPAIGN" --policy strict; echo $?
```

`gate` prints `gate PASS (strict)` and exits `0` only for a tested pass under the policy; every
exit code and verdict is listed in the [reference](../reference/exit-codes.md).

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
`rolloutlab --server http://127.0.0.1:8480 --token-file ~/.rolloutlab/bootstrap-token status <campaign>`
(release 0.1.1 and earlier: `--token "$(cat ~/.rolloutlab/bootstrap-token)"`).
The token is the bootstrap admin token that the first `serve` stores 0600 in
`$ROLLOUTLAB_HOME/bootstrap-token` (default `~/.rolloutlab/bootstrap-token`), or a token created
with `token create --server ...`; without `--token-file` the CLI reads `$ROLLOUTLAB_TOKEN_FILE`, then
`$ROLLOUTLAB_TOKEN`. A token created
without `--server` lives only in the local data dir and the server rejects it. `plan`, `rehearse`,
`approve`, `release pin`/`inspect`, `replay` and `inspect` ignore `--server` and always
open the local data dir: while the server runs, use the web UI, the REST API (`/v1/...`) or the
SDK for them, stop the server first, or give them a separate `ROLLOUTLAB_HOME` (or PostgreSQL).
Interrupting a local `plan`/`rehearse` (Ctrl-C or `--timeout`) cancels the campaign and removes its
lab containers and networks.
