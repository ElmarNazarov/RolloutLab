# Tasks

| # | Task | Tests |
|---|------|-------|
| T1 | Isolated lab namespace, policies, quota, infra readiness, teardown | internal/lab/kuberuntime_test.go::TestKubeRuntimeUpIsolatedNamespace |
| T2 | Restricted pods, writable paths, image users | internal/lab/kuberuntime_test.go::TestKubeRuntimePodsRestricted, internal/lab/kuberuntime_test.go::TestKubeImageUsersConfigurable |
| T3 | One writable-path definition for Docker and kube | internal/lab/kuberuntime_test.go::TestWritablePathsAlignedAcrossRuntimes |
| T4 | Replicas, in-lab names, stop | internal/lab/kuberuntime_test.go::TestKubeRuntimeReplicasAndAliases |
| T5 | Partition/heal, freeze UNSUPPORTED | internal/lab/kuberuntime_test.go::TestKubeRuntimePartitionHealFreeze |
| T5b | Delay proxy pod, latency by exec, unavailable proxy UNSUPPORTED | internal/lab/kuberuntime_test.go::TestKubeRuntimeDelayProxy, internal/lab/kuberuntime_test.go::TestKubeRuntimeDelayProxyUnavailable |
| T5c | MySQL lab database | internal/lab/kuberuntime_test.go::TestKubeRuntimeMySQLDatabase |
| T5d | Kafka broker and Memcached in the kube lab | internal/lab/kuberuntime_test.go::TestKubeRuntimeKafkaBroker, internal/lab/kuberuntime_test.go::TestKubeRuntimeMemcached |
| T5e | Stall through the delay proxy pod (mode stall/forward), UNSUPPORTED without a proxy, wrappers expose the stall mode | internal/lab/proxy/proxy_test.go::TestStallHoldsAllForwardedTraffic, internal/lab/proxy/proxy_test.go::TestModeStateParse, internal/lab/proxy/proxy_test.go::TestSetModeWaitsForProxy, internal/lab/kuberuntime_test.go::TestKubeRuntimeStallThroughProxy, internal/rehearsal/faults_test.go::TestFrontStallTargetsOnProxyStallRuntime, internal/rehearsal/faults_test.go::TestStallFaultThroughProxyMode, internal/campaign/labslots_test.go::TestLabWrappersReportStallMode |
| T5f | Image VOLUMEs recorded at pin and used by the kube lab | internal/releases/volumes_test.go::TestLockRecordsImageVolumes, internal/lab/pinvolumes_test.go::TestPinImageRecordsVolumes, internal/rehearsal/volumes_test.go::TestEnvCarriesPinnedImageVolumes, internal/lab/kuberuntime_test.go::TestKubeImageVolumesFromPin |
| T6 | Start failures and readiness timeout | internal/lab/kuberuntime_test.go::TestKubeRuntimeStartFailures |
| T6b | Small requests under the limits; unschedulable reason in the error | internal/lab/kuberuntime_test.go::TestKubePodsRequestBelowLimits, internal/lab/kuberuntime_test.go::TestKubeRuntimeUnschedulableReason |
| T7 | Stale, live and foreign namespaces | internal/lab/kuberuntime_test.go::TestKubeRuntimeStaleLab |
| T8 | Reaper | internal/lab/kuberuntime_test.go::TestKubeRuntimeReapOwned |
| T9 | Exec and logs confined to lab namespaces | internal/lab/kuberuntime_test.go::TestKubeRuntimeExecAndLogs |
| T10 | Runner RoleBinding, Forbidden retry, lab nodes | internal/lab/kuberuntime_test.go::TestKubeRuntimeRunnerRoleBinding |
| T11 | Boot lab mode | internal/boot/labmode_test.go::TestLabModeKube |
| T12 | Real API server admission and lab lifecycle (kind) | internal/lab/kind_test.go::TestKindAdmitsRestrictedLabObjects, internal/lab/kind_test.go::TestKindLabLifecycle |
| T12b | Kafka, Memcached, proxy delay, proxy stall, partition enforcement and pinned VOLUMEs on kind; fault rehearsal overlay | internal/lab/kind_test.go::TestKindLabFaultsKafkaMemcached, internal/lab/kind_test.go::TestKindPinnedImageVolumes, internal/rehearsal/kindoverlay_test.go::TestKindFaultRehearsalOverlay, scripts/dev/kind-e2e.sh |
| T13 | Helm kube profile | ci.yml job `deploy-config` (helm template, refusal without API CIDRs) |
| T14b | Result records the lab runtime; kind e2e requires kube and a created/deleted lab namespace | internal/campaign/labruntime_test.go::TestResultRecordsLabRuntime, scripts/dev/kind-e2e.sh |
| T14 | Kind end-to-end, TESTED_PASS | scripts/dev/kind-e2e.sh, workflow `kind-e2e` |
| T16 | Dedicated lab nodes: tolerations, placement on every pod, refusal without dedicated nodes, refusal of a pod on a shared node, env and Helm profile | internal/lab/labnodes_test.go::TestParseTolerations, internal/lab/labnodes_test.go::TestKubeOptionsDedicatedNodesFromEnv, internal/lab/labnodes_test.go::TestKubeLabPodsCarryPlacement, internal/lab/labnodes_test.go::TestKubeRuntimeRequiresDedicatedNodes, internal/lab/labnodes_test.go::TestKubeRuntimeRefusesPodOnSharedNode, ci.yml job `deploy-config` |
| T17 | Lost lab pods: detection, exec watch, infrastructure error in the trace, retry command | internal/lab/labnodes_test.go::TestKubeRuntimeLabLost, internal/lab/labnodes_test.go::TestKubeExecEndsWhenNodeLost, internal/rehearsal/lablost_test.go::TestSessionCloseRecordsLostLab, internal/cli/retry_test.go::TestRetryOnlyFailedCampaigns |
| T18 | Multi-node kind: placement, refusals, node-loss drill, restore drill | internal/lab/kind_test.go::TestKindDedicatedLabNodes, scripts/dev/kind-e2e.sh, workflow `kind-e2e` |
| T15 | Docs and traceability | scripts/spec/check.py |
