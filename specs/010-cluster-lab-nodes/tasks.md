# Tasks — 010 Dedicated lab nodes, node loss and retry

| ID | Status | Task | Requirements | Files | Tests | PR |
|---|---|---|---|---|---|---|
| T-010-01 | done | Lab tolerations and dedicated-node options from env; placement on every lab, proxy and runner pod | RL-FR-35; RL-NFR-12 | internal/lab/labnodes.go; internal/lab/kuberuntime.go; internal/lab/kubemig.go | internal/lab/labnodes_test.go::TestParseTolerations; internal/lab/labnodes_test.go::TestKubeOptionsDedicatedNodesFromEnv; internal/lab/labnodes_test.go::TestKubeLabPodsCarryPlacement | #21 |
| T-010-02 | done | Refuse labs without dedicated, tainted, Ready lab nodes and pods bound to shared nodes | RL-FR-35; RL-NFR-12 | internal/lab/labnodes.go | internal/lab/labnodes_test.go::TestKubeRuntimeRequiresDedicatedNodes; internal/lab/labnodes_test.go::TestKubeRuntimeRefusesPodOnSharedNode | #21 |
| T-010-03 | done | Lost lab detection and exec watch ending as INCONCLUSIVE | RL-T-29 | internal/lab/labnodes.go; internal/lab/kube.go | internal/lab/labnodes_test.go::TestKubeRuntimeLabLost; internal/lab/labnodes_test.go::TestKubeExecEndsWhenNodeLost | #21 |
| T-010-04 | done | Session records a lost lab as INFRA_ERROR | RL-T-29 | internal/rehearsal/rehearsal.go | internal/rehearsal/lablost_test.go::TestSessionCloseRecordsLostLab | #21 |
| T-010-05 | done | rolloutlab retry re-runs failed or INFRA_ERROR campaigns | RL-T-29 | internal/cli/cli.go; internal/app/app.go | internal/cli/retry_test.go::TestRetryOnlyFailedCampaigns | #21 |
| T-010-06 | done | Helm lab-node profile, control-plane anti-affinity and render refusals | RL-FR-35; RL-NFR-12 | deploy/helm/rolloutlab/values.yaml; deploy/helm/rolloutlab/templates/worker-lab.yaml; deploy/helm/rolloutlab/templates/_helpers.tpl; deploy/helm/rolloutlab/templates/control-plane.yaml | .github/workflows/ci.yml | #21 |
| T-010-07 | done | Multi-node kind cluster with a labelled, tainted lab node; placement test | RL-FR-35; RL-NFR-12; RL-T-29 | deploy/kind/kind-config.yaml; deploy/kind/values-lab-nodes.yaml | internal/lab/kind_test.go::TestKindDedicatedLabNodes; .github/workflows/kind-e2e.yml | #21 |
| T-010-08 | done | Kind drills: placement, refusals, node loss mid-campaign, retry, metadata and state restore | RL-T-29; RL-FR-35 | scripts/dev/kind-e2e.sh | scripts/dev/kind-e2e.sh; .github/workflows/kind-e2e.yml | #21 |
| T-010-09 | done | Drills recorded from CI (kind-e2e run 51106270368) in traceability and README | RL-T-29; RL-FR-35 | docs/specifications/traceability.yaml; README.md | .github/workflows/kind-e2e.yml | #31 |
| T-010-10 | open | Placement, node-loss and restore drills on a dedicated (non-kind) cluster | RL-FR-35; RL-T-29 | — | — | — |
