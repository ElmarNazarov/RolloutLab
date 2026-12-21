# Tasks

| # | Task | Tests |
|---|------|-------|
| T1 | Wire compatibility rules (table-driven, written first) | internal/grpcwire/compat_test.go::TestDiffRules, internal/grpcwire/compat_test.go::TestReservedNumberRules, internal/grpcwire/compat_test.go::TestEnumNumberReuse, internal/grpcwire/compat_test.go::TestDiffIsDeterministicAndCycleSafe, internal/grpcwire/compat_test.go::TestUnresolvedTypeIsNeverCompatible, internal/grpcwire/compat_test.go::TestFindingsAreBounded |
| T2 | Proto and descriptor-set parsing | internal/grpcwire/parse_test.go::TestParseProtoModel, internal/grpcwire/parse_test.go::TestParseProtoDenied, internal/grpcwire/parse_test.go::TestParseDescriptorSetMatchesSource, internal/grpcwire/parse_test.go::TestParsedContractsDiff |
| T3 | Unary codec | internal/grpcwire/parse_test.go::TestCodecRoundTrip |
| T4 | Built-in import, digest binding, denials | internal/releases/grpc_test.go::TestGRPCContractImport, internal/releases/grpc_test.go::TestGRPCContractDescriptorSet, internal/releases/grpc_test.go::TestGRPCContractDenied |
| T5 | Inventory change classes and unknowns | internal/inventory/grpc_test.go::TestGRPCWireChangesClassified, internal/inventory/grpc_test.go::TestGRPCCompatibleChangeAndMissingSide |
| T6 | IR mapping and gaps | internal/compiler/grpc_test.go::TestGRPCCompatibilityModelled, internal/compiler/grpc_test.go::TestGRPCUnapprovedOrUnmodelledIsAGap |
| T7 | Planner round trip (needs the planner binary) | internal/compiler/grpc_test.go::TestPlannerGRPCBreakingChange |
| T8 | Workload grpc actions | internal/workload/grpc_test.go::TestRunnerGRPC, internal/workload/grpc_test.go::TestRunnerGRPCServerErrorAndTransport, internal/workload/grpc_test.go::TestPlanGRPCAction, internal/workload/grpc_test.go::TestPlannedGRPCReadComparesAgainstLedger |
| T9 | Rehearsal codec wiring | internal/rehearsal/grpc_test.go::TestGRPCCallers |
| T10 | Docs, compatibility matrix and traceability | scripts/spec/check.py |
| T11 | Protocol declaration and grpc.health.v1 readiness | internal/inventory/protocol_test.go::TestServiceProtocol, internal/lab/protocol_test.go::TestBuildManifestCarriesProtocol, internal/workload/health_test.go::TestGRPCHealthCheck |
| T12 | Lab rehearsal with real gRPC replicas (docker) | internal/rehearsal/grpc_docker_test.go::TestDockerGRPCBreakingChange, internal/rehearsal/grpc_docker_test.go::TestDockerGRPCCompatibleChange |
