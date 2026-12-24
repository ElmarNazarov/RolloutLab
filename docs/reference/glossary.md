# Glossary

Terms used across RolloutLab's documentation, CLI, API and evidence. Exact verdict and exit-code
semantics are in [exit codes and verdicts](exit-codes.md); the requirements behind each term are in
the [technical specification](../specifications/technical-specification.md).

| Term | Meaning |
|---|---|
| **Action** | One step of a rollout plan: deploy a service version, run a migration or a backfill, flip a flag, drain or switch a channel. |
| **Approval** | A human reviewer's record that a digest-bound input (migration recipe, contract, invariant, workload, policy) may be used. It binds to the digest: a changed input needs a new approval. `--approve` records you as the reviewer; `rolloutlab approve` approves a waiting campaign. Models and imported bundles never approve. |
| **Backfill** | A data step that fills new columns or tables from existing data between the expand and contract phases. |
| **Bundle (Rollout Plan Bundle)** | The signed, replayable zip a campaign exports: release spec, IR, the selected plan with its steps and guards, the result, recovery evidence, coverage and checksums. `inspect` verifies it without executing anything; `replay` re-runs it; `gate --bundle` decides from it. |
| **Campaign** | One run of RolloutLab on one immutable release: inventory, model check and planning, then (in a full campaign) lab rehearsal, recovery experiments and packaging. It moves through `VALIDATING`, `WAITING_APPROVAL`, `QUEUED`, `MODELING`, `PLANNING`, `PROVISIONING`, `REHEARSING`, `RECOVERY_TESTING`, `VERIFYING` and `PACKAGING` (stages may be skipped) to a terminal state (`COMPLETED`, `FAILED`, `CANCELLED`, `BUDGET_EXHAUSTED`, `POLICY_DENIED`) and ends with a verdict. |
| **Candidate** | A rollout order the planner proposes (origin `model`) or one given with the release (origin `supplied`), such as the order the pull request proposes (`pr-author` in the reference example). Each candidate has a model verdict, a lab verdict and recovery verdicts. |
| **CAS** | Content-addressed storage for artifacts (traces, bundles, evidence): files under the data directory by default, an S3-compatible bucket in the team profile. |
| **Checkpoint** | The point after N completed steps of a candidate. Invariants are checked at every checkpoint; recovery is tried at the declared ones (`recover-check --checkpoint N`). |
| **Contract** | A declared interface between services or between a service and its data: an OpenAPI or gRPC API, an event schema (JSON or Avro) on a Kafka or RabbitMQ channel, a cache key pattern. The planner uses contracts to tell which versions can coexist. |
| **Counterexample** | The shortest sequence of actions that breaks an invariant, found in the model (and, when rehearsed, observed in the lab). |
| **Coverage** | What a verdict covers: whether the model was fully checked (`MODEL_CHECKED`) or met `UNKNOWN` facts, which components were modelled and rehearsed, and the listed gaps. A verdict never covers anything outside it. |
| **Data directory** | Local state of a personal install (`ROLLOUTLAB_HOME`, default `~/.rolloutlab`): file-backed metadata, file CAS, signing key and installed plugins. |
| **Drill** | A scripted operational exercise with recorded evidence, such as node loss and restore on the kind cluster or a point-in-time recovery. |
| **Evidence** | Everything a verdict rests on: model results, lab traces, oracle results, recovery trials, digests and approvals. Results are evidence-qualified: they state their scope instead of claiming safety. |
| **Expand / contract** | The migration pattern the reference example follows: add the new schema (expand), deploy code that works with both, backfill, then remove the old schema (contract). |
| **Fault** | A disturbance the lab injects during a rehearsal: a crash, a timeout, proxy latency, a stall, a worker interruption, out-of-order delivery or a network partition. |
| **Gate** | The deterministic CI decision on a campaign or a bundle. The strict gate exits `0` only for a tested pass that satisfies the policy; an advisory gate never blocks and never reports a pass. |
| **Holdout** | The locked, committed subset of RolloutBench cases that is never used for development or tuning; benchmark results on it are reported separately ([RolloutBench lab](../../benchmarks/lab/README.md)). |
| **Inventory** | The facts RolloutLab collects about a release from the registry and the source trees: services, versions, migrations and their structural effects, contracts, channels. Each fact carries its provenance (declared, static, observed or hypothesized). |
| **Invariant** | A property that must hold in every intermediate state of a rollout, for example "no row written by the old API lacks `shipping_status` after it was established". The oracle checks invariants in the lab. |
| **IR** | The intermediate representation the compiler builds from the release spec and the inventory: the typed transition model the planner explores. Its digest is part of the bundle and of replay comparison. |
| **Lab** | The disposable, network-isolated environment a campaign rehearses in: real containers of the old and new versions, the real database, brokers and caches, on internal networks without egress (Docker, or a lab namespace on a Kubernetes cluster). It never touches production; there is no deploy endpoint. |
| **Lab runtime** | Where labs run: the local Docker engine, a Kubernetes cluster the worker runs in (`ROLLOUTLAB_LAB_MODE=kube`), or an installed runtime-adapter plugin. |
| **Metadata store** | Where projects, releases, campaigns and audit records live: a file in the data directory (personal mode) or PostgreSQL (team profile). |
| **MCP** | Model Context Protocol. `rolloutlab mcp` and `/mcp` offer scoped, lab-only tools and a read-only evidence viewer to AI clients; approvals stay with people. |
| **Negative control** | The check that the oracle can see a violation at all: a candidate known to be unsafe in the model (usually the pull-request order) must be observed unsafe in the lab (`DETECTED:<candidate>`). Without a detected negative control no candidate becomes `TESTED_PASS`. |
| **Oracle** | The lab component that evaluates invariants and contract checks against the real database and services at every checkpoint, and decides pass or fail for each run. |
| **Planner** | The bounded search (`rolloutlab-planner`, Rust) over the transition model that ranks candidate orders and produces counterexamples. |
| **Policy** | Project rules for campaigns and gates: allowed runtimes, budgets, required approvals, gate mode and recovery requirements (for example a tested rollback). The builtin policy is the floor. |
| **Profile** | A supported combination of runtime, database, broker and framework (for example PostgreSQL 17 with FastAPI). Also the install shape: personal (one host, data directory) or team (PostgreSQL metadata, S3-compatible CAS). |
| **Project** | A registry of services, images, migrations, contracts, invariants, workloads and policies, created by `rolloutlab init` or imported. |
| **Recovery trial** | A recovery experiment at a checkpoint: rollback, reverse migration, roll forward or restore. `recovery-trials` runs them on demand for a finished campaign; they never produce a passing rollout gate. |
| **Recovery boundary** | The first irreversible step of a candidate: before it a rollback can be tried, after it only roll forward or restore. |
| **Registry** | The project directory with `rolloutlab.yaml`, release specs, recipes and `rolloutlab.lock.json` (pinned image digests). |
| **Rehearsal** | Running a candidate order step by step in the lab with the workload, faults and oracle checks, repeated to confirm the result. `rolloutlab rehearse` runs a full campaign with rehearsals. |
| **Release (release spec)** | The YAML that names the old and new versions of each service, the migrations, backfills, flags and the order the pull request proposes. Imported releases are immutable. |
| **Replay** | A fresh lab run of a bundle from its own inputs, without the model, compared with the signed result (IR, plan and verdict). |
| **RolloutBench** | The benchmark of curated release campaigns with expected outcomes, at model level and in the lab, with a locked holdout. |
| **Verdict** | The qualified outcome of a campaign or candidate, such as `TESTED_PASS`, `OBSERVED_UNSAFE`, `MODEL_UNSAFE`, `MODEL_ONLY`, `INCONCLUSIVE`, `NO_TESTED_PLAN`, `INFRA_ERROR`, `NOT_RUN` or `UNKNOWN`. There is no global "safe". See [exit codes and verdicts](exit-codes.md). |
| **Worker** | The process that runs campaigns and labs: in-process with `serve` or a local `rehearse`, or separate (`rolloutlab worker`, a Helm worker pod). It must run inside a container to join the lab networks. |
| **Workload** | The typed traffic the lab sends to each service version during a rehearsal, so that mixed-version reads and writes actually happen. |
