# Analyze — 012 Metrics, fair queue, overload and alerts

This folder was backfilled after delivery from PR #23 (986f90a) and PR #30 (29c7227); it was not
written before coding as SD-03 asks.

- IDs used: RL-NFR-08, RL-FR-34, RL-NFR-10, SD-03; all exist in the requirement index (specs/revision-manifest.json) and traceability.yaml.
- Coverage: scenario 1 maps to T-012-01; scenario 2 to T-012-02 and T-012-03; scenario 3 to T-012-04
  to T-012-07; scenario 4 to T-012-08 and T-012-09; scenario 5 to T-012-10 and T-012-11. Every done
  task names files and tests that exist.
- Recorded numbers (`benchmarks/README.md`, traceability): Compose run compose-20261222T162743Z
  (PostgreSQL metadata, one in-process worker): 20/20 completed, mean queue wait 0.64-0.74 s per fair
  project, Jain 0.997, max/min 1.16, 9 of 30 burst submissions refused with 429; kind CI run
  51043144428 (run kind-20261222T112735Z, 3 nodes, 1 API and 1 worker pod): 20/20 completed, Jain
  0.995, max/min 1.19, 9/30 refused with 429. An earlier single-process file-store run is kept as
  history only (`benchmarks/README.md`), superseded by the Compose and kind runs.
- Conflicts: none found with the technical specification (private) or ADRs. RL-NFR-08 asks for a "documented cluster"; the only
  cluster measured is kind with one worker, so RL-NFR-08 stays partial.
- Gaps (from traceability.yaml):
  - "Not measured with several workers or on a dedicated (non-kind) cluster, which needs
    owner-provided infrastructure." (RL-NFR-08; T-012-12)
  - "With several API replicas the backlog limit can be exceeded by up to the number of concurrent
    submissions (the check is serialised per project within one process)." (RL-NFR-08; T-012-13)
  - RL-FR-34 notes: "the alert rules have not run against a live Prometheus scraping a running plane
    yet." (T-012-14)
- Open assumptions: fairness with several workers follows from the same claim order (not measured);
  the 20-campaign load is representative of "small admitted jobs".
