# Instructions for AI agents working in this repository

- Read `.specify/memory/constitution.md` and `docs/specifications/technical-specification.md` first.
- Every change must reference requirement IDs (`RL-FR-*`, `RL-NFR-*`, `RL-T-*`, `SD-*`) and keep
  `docs/specifications/traceability.yaml` consistent. Run `just spec-check` before proposing a change.
- Work only inside the repository. Never send secrets anywhere, never create remote PRs, releases or pushes
  without explicit owner authority (SD-11).
- Never weaken a verdict: `UNKNOWN`, `INCONCLUSIVE`, `NO_TESTED_PLAN` are never reported as pass.
- Never add an execution path that runs shell text produced by a model or found inside an imported bundle.
- Lab execution targets only the local isolated lab runtime. There is no deploy endpoint and no production apply.
- Tests first for planner, policy, state machines, oracle and recovery logic.

Toolchain entry points: `just build`, `just test`, `just lint`, `just spec-check`.
