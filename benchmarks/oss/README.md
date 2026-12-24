# RolloutBench OSS scenarios

Real schema changes from open-source projects, rehearsed at pinned upstream commits. They answer the
stage-0 question of the specification (technical specification §1, §15, private): on a real project, does the final state pass
while the transition breaks, and does an alternative order really pass?
Requirements: RL-NFR-06, RL-T-08, RL-T-23 (and RL-FR-06 for the `uuid` fixture generator they needed).

| Scenario | Upstream (license) | Old → new (pinned) | Change | Upstream rollout order | RolloutLab (model) |
|---|---|---|---|---|---|
| `umami-visit-id` | [umami](https://github.com/umami-software/umami) (MIT) | v2.10.2 `a2245efa2defba71990fac3ece78e048e79729a0` → v2.11.0 `88da20ea7f9e34a3d09cf8503ae09bff63b254bc` | `website_event.visit_id` added, backfilled and set NOT NULL in one migration | container runs `prisma migrate deploy` before serving | upstream order `MODEL_UNSAFE`; planner order `MODEL_PASS`: add → roll ×2 → backfill → SET NOT NULL |
| `miniflux-api-key-hash` | [miniflux](https://github.com/miniflux/v2) (Apache-2.0) | `329307189a02fcdf33f33bead0a406a857f425a7` → `6f9bb6d362c7ae6a6c4875cb3c70c9685062cbbd` (in 2.3.6) | API keys stored as SHA-256: `token_hash` added, backfilled, NOT NULL, `token` dropped | `RUN_MIGRATIONS=1` migrates before serving | upstream order `MODEL_UNSAFE`; no passing order; `CODE_CHANGE_REQUIRED` |
| `supabase-auth-identity-pk` | [supabase/auth](https://github.com/supabase/auth) (MIT) | v2.115.1 `9b93ac1d988519354a59ecff573ba22718896971` → v2.116.0 `d8ec8015e50f6199786a9e5f05589888fa8862be` | `identities.id` renamed to `provider_id`, new uuid primary key `id` (PL/pgSQL DO blocks) | default command migrates, then serves | `INCONCLUSIVE` (unparsed statements are a coverage gap), `CODE_CHANGE_REQUIRED`, never a pass |

**Go/no-go case:** `umami-visit-id`. v2.11.0 on the migrated schema works (final state passes); the
upstream order breaks v2.10.2 replicas, which keep inserting page views without `visit_id` after
`SET NOT NULL`; the planner's order (the upstream statements split at their boundaries, unchanged)
passes. `TestDockerOSSUmamiGoNoGo` asserts the upstream order `OBSERVED_UNSAFE` and the planner's
order `TESTED_PASS` in the lab.

## Layout of a scenario

- `UPSTREAM` — repository, license, pinned old/new commits (plain key=value, never executed).
- `_upstream/` — upstream files copied byte for byte (license, migrations, data-access code, the files
  that show the upstream rollout order); `VENDORED` lists them with SHA-256. `NOTICE` gives attribution.
- `migrations/`, `db/baseline.sql` — derived from upstream (statements unchanged; the migration split at
  statement boundaries, supabase templates rendered with `Namespace=public`); each names its upstream
  source in `-- rolloutlab-source:` lines. `*_down.sql` files are written for the rehearsal.
- `app/old`, `app/new` — small Go programs on the shared `harness/` package that serve the upstream
  data-access statements of each revision over HTTP (verbatim for miniflux; the statements Prisma and
  pop issue for the upstream model and call site for umami and supabase auth). They are not the full
  upstream applications; header comments state the provenance of every statement.
- `rolloutlab.yaml`, `release.yaml` (candidate `pr-author` = upstream order), contracts, invariants,
  workload, policy, Compose topology — a normal RolloutLab project.

Nothing from upstream is built or run: the images are built from `app/<rev>` and `harness/` only.

## Reproduce

```sh
# 1. Fetch the pinned upstream commits (git only), re-hash the commit objects, and check every vendored
#    file and every derived statement against upstream.
benchmarks/oss/fetch.sh umami-visit-id /tmp/oss/umami
benchmarks/oss/fetch.sh miniflux-api-key-hash /tmp/oss/miniflux
benchmarks/oss/fetch.sh supabase-auth-identity-pk /tmp/oss/supabase-auth

# 2. Model level (planner binary in bin/, see scripts/dev/build-planner.sh); no Docker socket needed.
go test ./internal/campaign/ -run 'TestOSSScenariosModel|TestOSSVendoredDigests' -count=1 -v

# 3. Lab level: build the harness images, then run with a Docker socket (as the other lab suites).
benchmarks/oss/build-images.sh
ROLLOUTLAB_TEST_DOCKER=1 go test ./internal/campaign/ -run TestDockerOSSUmamiGoNoGo -count=1 -v -timeout 30m
ROLLOUTLAB_TEST_DOCKER=1 go test ./internal/rehearsal/ -run TestDockerOSS -count=1 -v -timeout 40m
```

The rehearsal tests run the upstream order and the roll-first order of each scenario:
`TestDockerOSSUmamiRehearsal` (planner order passes, upstream order fails),
`TestDockerOSSMinifluxRehearsal` and `TestDockerOSSSupabaseAuthRehearsal` (both orders fail).

## Comparison with the nearest analogs

`benchmarks/oss/comparison/run.sh` runs each tool from its official release image, pinned by digest,
on the same upstream change (one `change.sql` per scenario, exactly as upstream runs it) and writes the
raw outputs to `benchmarks/results/oss-comparison/raw/`. The classification is in
`benchmarks/results/oss-comparison.json`.

```sh
bash benchmarks/oss/comparison/run.sh
```

| Tool (image) | umami | miniflux | supabase auth |
|---|---|---|---|
| squawk 2.75.0 (`ghcr.io/sbdchd/squawk`) | warns on SET NOT NULL, for the table-scan lock; no mixed-version finding, no order | `ban-drop-column` ("may break existing clients"); the roll-first failure is invisible to SQL-only lint; no order | flags the PK swap (`ban-drop-constraint`, `adding-serial-primary-key-field`); the rename inside the DO block is not seen |
| eugene 0.8.5 (`ghcr.io/kaaveland/eugene`) | lock hints (E2 NOT NULL validation, E6, E9, …) | lock hints only; nothing on `DROP COLUMN token` | lock hints only |
| atlas 1.4.0 (`arigaio/atlas`) | not run: `migrate lint` requires an Atlas Pro login since v0.38 | not run | not run |
| pgroll 0.16.3 (`ghcr.io/xataio/pgroll`, `convert`) | add/alter column become versioned operations with `TODO` up/down SQL; backfill stays raw SQL | same, plus `drop_column` with `TODO` down | all three statements stay raw `sql` operations (no versioning) |
| RolloutLab | upstream order `MODEL_UNSAFE`, working order proposed | `MODEL_UNSAFE`, correctly no order, `CODE_CHANGE_REQUIRED` | `INCONCLUSIVE` (PL/pgSQL not interpreted), no pass |

Reading: the linters target lock and downtime safety and do that; none of them states that old and
new code cannot share the schema during the rollout, and none proposes an order. pgroll avoids the
problem by a different mechanism (versioned schemas) that needs hand-written up/down SQL and does not
cover raw SQL. RolloutLab finds the unsafe transition in all three and a working order where one
exists, but cannot interpret PL/pgSQL (reported as a gap, not a pass).

## Status and gaps (honest)

- Lab results are recorded below (umami go/no-go, miniflux and supabase auth rehearsals).
- Three scenarios, chosen by the RolloutLab authors: a small sample, not an independent benchmark.
- The harness serves the upstream statements, not the whole upstream application; umami and supabase
  statements are derived from ORM models, miniflux statements are verbatim.
- Atlas `migrate lint` was not compared (requires an account).
- Stage 0 also asks for 5–10 interviews with platform/backend engineers. None were done; there is no
  interview data in this repository.

## Lab results

`TestDockerOSSUmamiGoNoGo` passes: the upstream umami order is `OBSERVED_UNSAFE` (old replicas fail once `visit_id` is NOT NULL) and the planned order is `TESTED_PASS` with rollback tested at steps 2 and 4. `TestDockerOSSMinifluxRehearsal` and `TestDockerOSSSupabaseAuthRehearsal` show that both migrate-first and roll-first orders fail, so no order passes without a code change.
