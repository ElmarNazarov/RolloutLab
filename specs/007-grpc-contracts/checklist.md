# Checklist

- [x] Compatibility rules have table-driven tests written before the implementation (T-007-01).
- [x] Every severity has positive cases; unresolved types and truncated diffs are never compatible.
- [x] Parser denials: syntax error, missing import, import outside the root, file cap, cancellation, bad descriptor set.
- [x] Approval digest binds imported files (edit of an imported file changes the digest).
- [x] Breaking verdict leaves no model plan; lossy is INCONCLUSIVE; compatible adds no constraint (planner test needs the binary).
- [x] Unapproved contracts are coverage gaps, not modelled facts.
- [x] grpc workload actions dial only lab instances; no proxy, no redirects; unsupported cases never OK.
- [x] Planner round trip run with the Linux planner binary (TestPlannerGRPCBreakingChange passes).
- [x] Example gRPC service image (grpc-go, grpc.health.v1, non-root) builds for v1, v2 and v2-compatible.
- [x] Docker rehearsal tests with real gRPC replicas run green (TestDockerGRPCBreakingChange, TestDockerGRPCCompatibleChange).
- [x] Docs cite requirement IDs only; README and CHANGELOG were updated afterwards in PR #10.
