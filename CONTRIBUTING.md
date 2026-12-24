# Contributing

Thank you for helping. RolloutLab is specification-driven: behaviour is defined in a technical
specification that is kept private (owner and maintainers only). Every requirement in it has a stable
public ID (`RL-FR-*`, `RL-NFR-*`, `RL-T-*`, `SD-*`), and each ID is traced to features, code, tests
and pull requests in [docs/specifications/traceability.yaml](docs/specifications/traceability.yaml).
The public index of IDs, with the digests of the private documents, is
[specs/revision-manifest.json](specs/revision-manifest.json). You do not need the private text to
contribute: the IDs, the traceability file and the feature folders under [specs/](specs/README.md)
describe what each part must do.

## Workflow

1. **Find the requirement.** Every change references `RL-FR-*`, `RL-NFR-*`, `RL-T-*` or `SD-*` IDs in
   the commit message and pull request. A behaviour change that no requirement covers starts as a
   GitHub issue; maintainers record the RFC in the internal repository and decide on it (SD-10).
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
| `just spec-check` | Gate tests, then every check: requirements fresh against the private specification (reported as `SKIPPED` without the internal clone, see below), one traceability entry per ID, lifecycle statuses (verified needs tests, verified/accepted carry no gaps, accepted needs a matching approval), links (feature folders, `T-NNN-XX` tasks in that feature's `tasks.md`, integer PR numbers, existing release tags), artifacts and declared tests, orphan IDs, full Draft 2020-12 schema validation, approval records and **unapproved changes**, stale evidence. Warnings (documents awaiting approval, possibly stale evidence) do not fail it. |
| `just spec-trace` | Prints ID, status, test and gap counts, features, tasks, PRs and releases for every requirement. |
| `just spec-contract-check` | Schema checks only (`schemas/*/*.json` and the approval record schema). |
| `just spec-release-check` | Release gate: all checks, and fails while any requirement is not `accepted`, while the constitution, the technical specification or a proposed RFC awaits the owner, or when the internal clone is missing. |
| `just spec-backfill` | Links requirements to feature folders and tasks (`backfill_features.py`) and to merged PRs and release tags (`backfill_prs.py`, from the `(#N)` squash subjects on main); commit the result. |
| `python3 scripts/spec/check.py --digest SUBJECT` | Prints the revision an approval record of `constitution`, `master` (the technical specification), `rfc-NNNN` or a requirement ID must carry (documents: from the internal clone when present, else from `specs/revision-manifest.json`). |

Approvals belong to the owner (and, for accepting requirements, maintainers): the procedure and the
record format are in [docs/approvals/README.md](docs/approvals/README.md). Contributors and agents
never write approval records.

## Internal specification (maintainers)

The technical specification, the requirement texts extracted from it, the constitution, the Spec Kit
templates and the RFCs live in the private repository `ElmarNazarov/RolloutLab-internal`.

- Maintainers keep a local clone of it at `.internal/` in the repository root (the folder is
  ignored by git), or set `RL_INTERNAL_DIR` to a clone elsewhere. Paths inside the clone are the
  same as before (`docs/specifications/technical-specification.md`, `.specify/...`,
  `docs/rfcs/...`).
- `specs/revision-manifest.json` is the public record the gate uses without the private text: the
  list of requirement IDs, the sha256 digests of the technical specification, the constitution and
  each RFC, and each RFC's status. It contains no specification text. Regenerate it with
  `just spec-extract` (`python3 scripts/spec/extract_requirements.py`), which needs the internal
  clone.
- Without the internal clone, `just spec-check` still runs every check (traceability, lifecycle,
  links, artifacts and tests, orphan IDs, JSON Schemas, approval records and digests via the
  manifest, stale evidence) and prints one explicit line for the only check that needs the private
  text:
  `SKIPPED: requirements freshness against the Master (internal specification not available: set RL_INTERNAL_DIR or clone ElmarNazarov/RolloutLab-internal into .internal)`.
  A skipped check is never reported as a pass. With the internal clone, that check runs too.
- Public CI runs without the internal clone, so its log shows that `SKIPPED` line.
- `just spec-release-check` (the release gate) fails when the internal clone is missing.

## Engineering rules

These rules apply to every contributor. AI coding agents follow the same rules.

- **Reference requirement IDs.** Every change names its `RL-FR-*`, `RL-NFR-*`, `RL-T-*` or
  `SD-*` IDs in commits, tests and pull requests, and keeps
  `docs/specifications/traceability.yaml` consistent. Run `just spec-check` before proposing a
  change.
- **Tests first** for the planner, policy, state machines, oracle and recovery logic: write a failing
  test, then the fix.
- **Never weaken a verdict.** `UNKNOWN`, `INCONCLUSIVE` and `NO_TESTED_PLAN` are never reported as
  pass.
- **No model-written shell.** Never add an execution path that runs shell text produced by a model or
  found inside an imported bundle.
- **Lab only.** Lab execution targets only the local isolated lab runtime. There is no deploy endpoint
  and no production apply.
- **No secrets.** Never commit or send secrets; use synthetic test data.
- **Conventional Commits:** `type(scope): summary (IDs)`, for example
  `fix(api): bound slow request bodies (RL-NFR-08)`.
- **Owner authority.** Remote pushes, pull requests and releases happen only under the owner's
  authority (SD-11).

## Commits

Small, atomic commits with a conventional prefix (`feat:`, `fix:`, `test:`, `docs:`, `deploy:`, …)
and the requirement IDs in the body.

## Code of conduct

See [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
