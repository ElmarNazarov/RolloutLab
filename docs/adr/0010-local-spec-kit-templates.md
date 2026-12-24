# 0010 Spec Kit folder conventions with local versioned templates

Status: accepted by the implementer (SD-03, SD-07); confirmed by the owner on 2026-12-24 under SD-01 together with the
constitution and Master approvals (docs/approvals/APR-0001.yaml, APR-0002.yaml; recorded by the AI assistant (Claude Code session, 2026-12-24) on the owner's explicit delegation).

**Context.** Master §16 makes SDD mandatory and names GitHub Spec Kit as the main development
workflow, pinned at stage 0 and never a runtime dependency; it allows local templates and scripts
that keep the same process when the client does not fit. SD-03 asks for a feature folder
`specs/NNN-short-name/` with spec, clarify, plan, checklist, tasks and analyze before coding. The
repository had the Spec Kit layout (`.specify/memory/constitution.md`, `specs/`) but an empty
`.specify/templates/`, no pinned Spec Kit version and no check that the folders are complete. The
build and CI pipeline must stay offline and reproducible: no tool fetched from the network at check
time, no agent-specific command files, and checks in the Python standard library like
`scripts/spec/check.py`.

**Decision.** Keep the Spec Kit conventions and do not install or pin the Spec Kit CLI:

- layout: `.specify/memory/constitution.md`, `.specify/templates/`, `specs/NNN-short-name/`;
- six files per feature, one per Spec Kit step: `spec.md` (specify), `decisions.md` (clarify),
  `plan.md`, `checklist.md`, `tasks.md`, `analyze.md`;
- local, versioned templates for the six files in `.specify/templates/` (`*-template.md`), changed
  only by a reviewed commit like any other contract;
- tasks are a fixed table (ID `T-NNN-MM`, status, requirement IDs, files, tests, PR) so the link
  ID → feature → task → test → PR is machine-checked;
- `scripts/spec/check_features.py` (stdlib only, unit-tested) runs in `just spec-check` and the CI
  `spec` job: the six files exist, task IDs are unique and well formed, every requirement ID exists
  in `docs/specifications/traceability.yaml`, done tasks name files and tests that exist, and
  `specs/README.md` indexes every folder.

Folders written after delivery (009 to 017) say so; they record the work, they do not claim it was
specified before coding.

**Consequences.** No network access and no extra dependency in the pipeline; the process is the same
as Spec Kit's (specify → clarify → plan → checklist → tasks → analyze), but the Spec Kit slash
commands and their generated agent files are not used, and template changes upstream are not picked
up automatically. Adopting the Spec Kit CLI later means pinning a version and mapping its templates to
these six files; the checker keeps working on the folders either way.

**Alternatives.** Pin and vendor the Spec Kit CLI (adds a Python tool and agent-specific files the
pipeline does not need; its templates do not have the task table the checker relies on); no templates
and free-form folders (no machine check, which is how SD-03 stayed open).
