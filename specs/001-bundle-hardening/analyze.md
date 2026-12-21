# Analyze

- IDs used: RL-FR-27, RL-FR-04, RL-FR-10, RL-T-02, RL-NFR-19, SD-03, SD-05; all exist in requirements.yaml and traceability.yaml.
- Every test named in tasks.md exists with that exact name and is declared in traceability (RL-FR-27, RL-FR-04, RL-FR-10).
- Conflict check: the tree cap was raised from 64 MiB to 256 MiB only so a maximal file fits; the release budget (128 MiB)
  bounds the total. The zip limits of §17.3 are unchanged and now also enforced by `bundle.Build`.
- Resolved: export of a bundle the importer would refuse fails with `RESOURCE_LIMIT` (TestBuildEnforcesImportLimits).
- Open assumptions: the Windows job passes on its first run (unverified until CI runs; the gap stays open).
  The default memory peak is bounded by the release budget plus one tree read in flight; not measured here.
