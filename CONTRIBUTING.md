# Contributing

Thank you for helping. RolloutLab is specification-driven: behaviour is defined in
[docs/specifications/technical-specification.md](docs/specifications/technical-specification.md),
summarized as stable IDs in `requirements.yaml` and traced in `traceability.yaml`.

## Workflow

1. **Find the requirement.** Every change references `RL-FR-*`, `RL-NFR-*`, `RL-T-*` or `SD-*` IDs in
   the commit message and pull request. A behaviour change that no requirement covers needs an RFC
   in `docs/rfcs/` first (SD-10).
2. **Tests first** for planner, policy, state machines, oracle, recovery and bug fixes: write the
   failing test, then the fix (SD-05). Cover positive, negative, missing-information and denial cases.
3. **Contracts first.** A change to a schema under `schemas/` or to `internal/api/openapi.yaml` comes
   with compatibility notes and SDK updates (SD-04).
4. **Keep traceability honest.** Update `docs/specifications/traceability.yaml`: use the lifecycle
   statuses (`planned`, `specified`, `ready`, `implemented`, `verified`, `accepted`, `blocked`)
   and keep work `implemented` with its gaps rather than claiming more than is tested. Only an
   approval record in `docs/approvals` makes an entry `accepted` (see below). Run `just spec-check`.
5. **Verdicts are never weakened.** `UNKNOWN`, `INCONCLUSIVE`, `NO_TESTED_PLAN` and `MODEL_ONLY` must
   never be reported as pass anywhere (CLI, API, UI, MCP, CI).
6. Run `just lint test` (and `just test-lab` for lab code) before opening a pull request, and fill in
   the pull request template.

## Spec gate commands

The spec gate is `scripts/spec/check.py` (SD-02, SD-07, SD-09, SD-12). It needs Python 3.13 and the
hash-pinned `jsonschema` of `scripts/spec/requirements.txt` (`just spec-deps`); without it the gate
fails with an install instruction. On a host without Python, build the image once with
`just spec-image` (`scripts/spec/Dockerfile`, the same pinned set CI installs) and run any command
below as `docker run --rm -v "$PWD:/src" -w /src rl-spec:local python scripts/spec/check.py [flag]`.

| Command | What it does |
|---|---|
| `just spec-check` | Gate tests, then every check: requirements fresh, one traceability entry per ID, lifecycle statuses (verified needs tests, verified/accepted carry no gaps, accepted needs a matching approval), links (feature folders, `T-NNN-XX` tasks in that feature's `tasks.md`, integer PR numbers, existing release tags), artifacts and declared tests, orphan IDs, full Draft 2020-12 schema validation, approval records and **unapproved changes**, stale evidence. Warnings (documents awaiting approval, possibly stale evidence) do not fail it. |
| `just spec-trace` | Prints ID, status, test and gap counts, features, tasks, PRs and releases for every requirement. |
| `just spec-contract-check` | Schema checks only (`schemas/*/*.json` and the approval record schema). |
| `just spec-release-check` | All checks, and fails while any requirement is not `accepted`, or the constitution, the Master or a proposed RFC awaits the owner. |
| `just spec-backfill` | Links requirements to feature folders and tasks (`backfill_features.py`) and to merged PRs and release tags (`backfill_prs.py`, from the `(#N)` squash subjects on main); commit the result. |
| `python3 scripts/spec/check.py --digest SUBJECT` | Prints the revision an approval record of `constitution`, `master`, `rfc-NNNN` or a requirement ID must carry. |

Approvals belong to the owner (and, for accepting requirements, maintainers): the procedure and the
record format are in [docs/approvals/README.md](docs/approvals/README.md). Contributors and agents
never write approval records.

## Commits

Small, atomic commits with a conventional prefix (`feat:`, `fix:`, `test:`, `docs:`, `deploy:`, …)
and the requirement IDs in the body.

## Code of conduct

See [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
