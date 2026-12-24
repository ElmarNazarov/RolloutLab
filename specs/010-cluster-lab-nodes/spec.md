# 010 Dedicated lab nodes, node loss and retry (RL-FR-35, RL-NFR-12, RL-T-29)

Backfilled after delivery from PR #21; SD-03 asks for this folder before coding.

## Problem

The Kubernetes lab runner (specs/004-cluster-lab) put each lab in its own namespace, but a
namespace alone is not a security boundary (specification section 11, threat model T15): lab pods
could share nodes with the control plane. A lab node lost mid-campaign had no defined outcome, and
a campaign that failed for infrastructure reasons could not be re-run. RL-T-29 asks for node loss
and restore drills; RL-FR-35 asks for a dedicated runner with isolation in the team and cluster
deployment. PR #31 later recorded the drills from CI.

## Requirements

- RL-FR-35: lab, delay proxy and migration runner pods carry the lab node selector and tolerations;
  Helm `worker.kube.labTolerations`, `requireDedicatedNodes`, `keepControlPlaneOffLabNodes`.
- RL-NFR-12: with dedicated nodes required, labs are refused without labelled and tainted lab nodes,
  and lab pods bound elsewhere are refused; never a pass.
- RL-T-29: lost lab nodes end as INCONCLUSIVE / INFRA_ERROR, `rolloutlab retry` re-runs a failed
  or INFRA_ERROR campaign; node-loss and restore drills on a multi-node kind cluster.

## Acceptance scenarios

1. **Placement.** Given the kind lab-node profile (`deploy/kind/values-lab-nodes.yaml`), when the
   kind tests and rehearsals run, then every lab pod ran on the lab node and no control-plane pod did.
2. **Refusal without dedicated nodes.** Given `requireDedicatedNodes`, when no node carries the lab
   labels, or a labelled node is not tainted for the lab, then the lab is refused before anything is
   created (UNSUPPORTED, recorded as INFRA_ERROR); when no lab node is Ready, INCONCLUSIVE.
3. **Pod on a shared node.** Given dedicated nodes, when a lab pod is bound to another node, then the
   lab is refused.
4. **Node loss.** Given a campaign running on the lab node, when the node is stopped (`docker stop`),
   then execs into its pods end as INCONCLUSIVE, the session records INFRA_ERROR naming the lost
   node, no lease stays live, and lab namespaces are cleaned up after the node returns.
5. **Retry.** Given a failed or INFRA_ERROR campaign, when `rolloutlab retry` runs, then a new
   attempt starts; after the node returns it reaches TESTED_PASS in the drill.
6. **Restore drill.** Given the metadata database and the state volume are backed up and destroyed,
   when they are restored, then campaigns, verdicts, matrix and bundle are identical and the
   pre-disaster bundle is valid and trusted.

## Deny and edge cases

- `requireDedicatedNodes` without tolerations, or a toleration without a key, fails to render.
- Lab pods tolerate a lost node for 30 s; a kubelet heartbeat lease stale for 40 s counts as lost.
- A failure on a lost node is INFRA_ERROR, never a finding or a pass.
- `rolloutlab retry` refuses campaigns that did not fail.

## Non-goals

- Certifying a dedicated (non-kind) cluster, cloud node pools or other CNIs.
- Moving running labs to another node; a lost lab is re-run as a new attempt.
