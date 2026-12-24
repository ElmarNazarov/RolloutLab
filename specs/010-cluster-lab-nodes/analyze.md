# Analyze — 010 Dedicated lab nodes, node loss and retry

This folder was backfilled after delivery from PR #21 (345301b) and PR #31 (37c70c5); it was not
written before coding as SD-03 asks. PR #21 also extended specs/004-cluster-lab (scenario 9, tasks
T-004-23 to T-004-25); this folder describes the same work as its own feature and does not replace 004.

- IDs used: RL-FR-35, RL-NFR-12, RL-T-29, SD-03; all exist in the requirement index (specs/revision-manifest.json) and traceability.yaml.
- Coverage: scenario 1 maps to T-010-01, T-010-07 and T-010-08; scenarios 2 and 3 to T-010-02 and
  T-010-06; scenario 4 to T-010-03, T-010-04 and T-010-08; scenario 5 to T-010-05 and T-010-08;
  scenario 6 to T-010-08. Every done task names files and tests that exist.
- Evidence: kind-e2e workflow run 51106270368 on main (multi-node kind: control plane, dedicated
  lab node, general worker) recorded placement, refusals before any lab namespace, node loss ending
  INFRA_ERROR with no live lease, a retry reaching TESTED_PASS and a restore drill with identical
  matrix and bundle (RTO 3 s), as quoted in traceability.yaml.
- Conflicts: the RL-NFR-12 notes in traceability.yaml still say the multi-node kind steps are
  "pending their first CI run", and the RL-FR-35 and RL-T-29 notes keep the sentence "kind-level
  evidence is pending the first CI run" before the recorded CI evidence. These notes are stale since
  PR #31; traceability.yaml is not edited by this folder.
- Gaps (stated plainly: there is no dedicated non-kind cluster and no drill has run on a real cluster):
  - "Only kind is exercised; a dedicated (non-kind) cluster has not been run (other CNIs, placement
    on real dedicated node pools, registry pulls and real node loss are not proved)." (RL-FR-35)
  - "Node loss and restore drills on a real dedicated (non-kind) cluster were not executed (cloud
    node pools, real node failure modes, production-sized restore)." (RL-T-29)
  - Node loss in kind is a `docker stop` of the node container, not a real machine or network
    failure. RL-FR-35 and RL-T-29 stay partial.
- Open assumptions: kindnet's NetworkPolicy and the kind taint behaviour match a production CNI and
  node pool; the 30 s / 40 s loss thresholds suit real clusters (not measured).
