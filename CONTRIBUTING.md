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
4. **Keep traceability honest.** Update `docs/specifications/traceability.yaml`; mark work `partial`
   with gaps rather than claiming more than is tested. Run `just spec-check`.
5. **Verdicts are never weakened.** `UNKNOWN`, `INCONCLUSIVE`, `NO_TESTED_PLAN` and `MODEL_ONLY` must
   never be reported as pass anywhere (CLI, API, UI, MCP, CI).
6. Run `just lint test` (and `just test-lab` for lab code) before opening a pull request, and fill in
   the pull request template.

## Commits

Small, atomic commits with a conventional prefix (`feat:`, `fix:`, `test:`, `docs:`, `deploy:`, …)
and the requirement IDs in the body.

## Code of conduct

See [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
