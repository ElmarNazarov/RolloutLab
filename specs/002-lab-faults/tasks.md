# Tasks

| # | Task | Tests |
|---|------|-------|
| T1 | Delay pipe, jitter, state file | internal/lab/proxy/proxy_test.go::TestDelayPerDirection, internal/lab/proxy/proxy_test.go::TestZeroLatencyPassthrough, internal/lab/proxy/proxy_test.go::TestJitterBoundsAndOrder, internal/lab/proxy/proxy_test.go::TestLatencyChangeAppliesToOpenConnection, internal/lab/proxy/proxy_test.go::TestStateParse, internal/lab/proxy/proxy_test.go::TestSetWaitsForProxy |
| T2 | Proxy container hardening, image context, manifest validation, SetLatency without proxy | internal/lab/latency_test.go::TestProxyContainerSpecHardening, internal/lab/latency_test.go::TestProxyImageContext, internal/lab/latency_test.go::TestValidateLatencyProxyNeedsPort, internal/lab/latency_test.go::TestSetLatencyWithoutProxyUnsupported |
| T3 | Workload schema: `stall`, `latencyMs`, `jitterMs` | internal/releases/faults_test.go::TestWorkloadFaultSchema |
| T4 | Rehearsal delay/stall faults and proxied targets | internal/rehearsal/faults_test.go::TestDelayFaultProxyLatency, internal/rehearsal/faults_test.go::TestDelayFaultWithoutProxyUnsupported, internal/rehearsal/faults_test.go::TestFrontDelayTargets, internal/rehearsal/channels_test.go::TestNetworkFaults |
| T5 | Worker interruption inside a run | internal/rehearsal/faults_test.go::TestWorkerInterruptSingleReplica, internal/rehearsal/faults_test.go::TestWorkerInterruptSeveralReplicas, internal/rehearsal/faults_test.go::TestWorkerInterruptUnsupported, internal/workload/workload_test.go::TestRunHookedMidWindow |
| T6 | Docker: proxy latency on a real lab | internal/lab/latency_docker_test.go::TestDockerDelayProxyLatency |
| T7 | Docker: worker interruption in a warehouse run | internal/rehearsal/faults_docker_test.go::TestDockerWorkerInterrupt |
| T8 | Image, ADR 0007, docs, traceability | scripts/spec/check.py |
