# Analyze

- IDs used: RL-FR-27, RL-FR-04, RL-FR-10, RL-T-02, RL-NFR-19, SD-03, SD-05; all exist in requirements.yaml and traceability.yaml.
- No orphan test IDs: every test in tasks.md is declared in traceability (RL-FR-27, RL-FR-04, RL-FR-10).
- Conflict check: tree cap raised from 64 MiB to 256 MiB only so a maximal file fits; zip limits of §17.3 are untouched.
- Open assumptions: (a) the Windows job passes on the first run (unverified until CI runs; gap stays); (b) bundle export of a source
  file above the per-entry bundle limit (64 MiB) fails loudly, which matches the default file cap.
