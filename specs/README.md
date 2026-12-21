# Feature folders

Each larger part of the product has a feature folder `specs/NNN-short-name/` (Master §16.3) that is
written before coding: `spec.md` (requirement IDs, scenarios, non-goals, error/deny/edge cases),
`decisions.md` (clarified questions and reversible defaults), `plan.md`, `checklist.md`,
`tasks.md` (each task with its test IDs) and `analyze.md` (consistency check: no orphan IDs, open
assumptions). Folders are living documents: a change of requirement is recorded in them and in
`docs/specifications/traceability.yaml`, which maps IDs to features, artifacts and tests; they never
replace the Master specification or the constitution.
