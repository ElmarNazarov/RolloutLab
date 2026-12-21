# Tasks

| # | Task | Tests |
|---|------|-------|
| T1 | Route recognition (Go net/http, chi-style, NestJS, Express, FastAPI) | internal/inventory/surface_test.go::TestSurfaceGoNetHTTPRoutes, internal/inventory/surface_test.go::TestSurfaceNestJSRoutes, internal/inventory/surface_test.go::TestSurfaceFastAPIRoutes, internal/inventory/surface_test.go::TestNormalizeRoutePath |
| T2 | Producer/consumer recognition (RabbitMQ, Kafka, NestJS microservices), import gating | internal/inventory/surface_test.go::TestSurfaceMessaging, internal/inventory/surface_test.go::TestSurfaceIgnoresUnrelatedCalls |
| T3 | Surface vs contracts: unknowns and source-level changes | internal/inventory/surface_check_test.go::TestCheckSurfaceAgainstContracts, internal/inventory/surface_check_test.go::TestCheckSurfaceUnrecognisedFrameworkAndDirection, internal/inventory/surface_check_test.go::TestWarehouseSurfaceMatchesContracts |
| T4 | Go reference project (API + worker) inventory | internal/inventory/reference_apps_test.go::TestGoReferenceAppInventory |
| T5 | NestJS reference project inventory | internal/inventory/reference_apps_test.go::TestNestJSReferenceAppInventory |
| T6 | Lab manifests of both projects | internal/lab/reference_apps_test.go::TestGoReferenceAppManifest, internal/lab/reference_apps_test.go::TestNestJSReferenceAppManifest |
| T7 | Model and planner | internal/compiler/reference_apps_test.go::TestReferenceAppsIR, internal/compiler/reference_apps_test.go::TestPlanReferenceApps |
| T8 | Docker rehearsals (docker, run centrally) | internal/rehearsal/reference_apps_docker_test.go::TestDockerNestJSReferenceRehearsal, internal/rehearsal/reference_apps_docker_test.go::TestDockerGoReferenceRehearsal |
| T8b | Portless replica refused; worker readiness endpoint | internal/lab/reference_apps_test.go::TestBuildRejectsPortlessReplica, internal/lab/reference_apps_test.go::TestGoReferenceAppManifest |
| T10 | franz-go Kafka recognition | internal/inventory/surface_test.go::TestSurfaceFranzGoKafka |
| T11 | Go Kafka worker project (inventory, manifest, model, plan) | internal/inventory/reference_apps_test.go::TestGoKafkaReferenceAppInventory, internal/lab/reference_apps_test.go::TestGoKafkaReferenceAppManifest, internal/compiler/reference_apps_test.go::TestReferenceAppsIR, internal/compiler/reference_apps_test.go::TestPlanReferenceApps |
| T12 | NestJS worker project (inventory, manifest, model, plan) | internal/inventory/reference_apps_test.go::TestNestJSWorkerReferenceAppInventory, internal/lab/reference_apps_test.go::TestNestJSWorkerReferenceAppManifest, internal/compiler/reference_apps_test.go::TestPlanReferenceApps |
| T13 | Docker rehearsals of the worker projects (docker, run centrally) | internal/rehearsal/reference_apps_docker_test.go::TestDockerGoKafkaReferenceRehearsal, internal/rehearsal/reference_apps_docker_test.go::TestDockerNestJSWorkerRehearsal |
| T14 | `rolloutlab init --example`, module archive | examples/embed_test.go::TestModulesArchiveMatchesSourceTree, examples/embed_test.go::TestModArchiveRoundTripAndSafety, examples/embed_test.go::TestEveryExampleWrites, internal/cli/cli_test.go::TestInitExamples |
| T9 | Docs, compatibility matrix, traceability | review |
