# Decisions — 008 Real open-source scenarios

<!-- Written from what PR #16 and PR #26 delivered. -->

- D1 (reversible): three scenarios (umami `05_add_visit_id`, miniflux `api_keys.token_hash`, supabase auth
  `identities.provider_id`) chosen by the RolloutLab authors because each changes a column that old code
  still uses during the rollout; a small, non-independent sample (stated in benchmarks/oss/README.md).
- D2: upstream is pinned by full commit SHA-1 and fetched with git only; `fetch.sh` re-hashes the commit
  objects, compares vendored files byte for byte and checks every derived statement. Nothing from upstream is
  built or run (engineering rule in CONTRIBUTING.md; no execution path for foreign or bundle-supplied code). The lab runs in the
  isolated Docker lab (docs/adr/0002-docker-engine-lab-with-internal-networks.md).
- D3 (reversible): instead of the full upstream applications, a shared Go `harness/` serves the upstream
  data-access statements of each revision (verbatim for miniflux, derived from the ORM model and call site for
  umami and supabase auth). Header comments give the provenance of every statement.
- D4: upstream migrations are split only at statement boundaries, statements unchanged
  (`-- rolloutlab-source:` lines); `*_down.sql` files are written for the rehearsal and marked as such.
- D5: the upstream rollout order is the supplied candidate `pr-author`; the planner's order is never
  hand-written.
- D6: PL/pgSQL `DO` blocks are not interpreted; they are a coverage gap and the campaign is `INCONCLUSIVE`,
  never a pass (supabase auth).
- D7: UUID primary keys without a database default get a `uuid` fixture generator, deterministic per seed
  (RL-FR-06), instead of a scenario-specific workaround.
- D8 (reversible): analogs run from their official release images pinned by digest on the same change files;
  raw outputs are committed. A tool that cannot run without an account (Atlas `migrate lint`) is recorded as
  `NOT_RUN`, never as a result.
- D9: PR #26 reuses the three scenarios unchanged as RolloutBench lab v1 bases (`OSS: true` in
  internal/benchlab/catalog.go: release and candidates as committed).
- D10 (awaiting owner): Stage 0 interviews with platform/backend engineers are an owner activity; no interview
  data is created in the repository.
