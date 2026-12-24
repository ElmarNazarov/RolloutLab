# Checklist

- [x] Every rule in spec.md has a test (tasks.md); the T-005-01/T-005-02 tests were written before `ScanSurface`, the T-005-03 tests together with `checkSurface`.
- [x] Unknown, never pass: unrecognised frameworks, undeclared routes, missing event contracts and non-literal names are gaps.
- [x] The FastAPI warehouse gets no new unknowns and no route changes (TestWarehouseSurfaceMatchesContracts).
- [x] Reference SQL is static (no dynamic SQL unknowns) and gives the same per-version usage as the FastAPI app.
- [x] Images: pinned base tags, non-root uid 10001, Go modules and npm lockfiles committed.
- [x] Lab: only the local isolated lab runtime; broker and database URLs rewritten to lab-only credentials.
- [x] Planner returns the expected order for both projects with the current planner binary.
- [x] NestJS Docker rehearsal green (first central run).
- [x] Go Docker rehearsal green: first run INCONCLUSIVE (worker had no readiness port); fixed, the re-run passed (traceability RL-FR-12).
- [x] Reference images built (all six).
- [x] Go Kafka and NestJS worker projects: inventory, manifest, IR and planner tests green; worker images build.
- [x] TestDockerGoKafkaReferenceRehearsal and TestDockerNestJSWorkerRehearsal green in the Docker lab (traceability RL-FR-12, RL-FR-16).
- [x] `rolloutlab init --example` for every project; module archive equal to the source tree.
- [x] Traceability updated for RL-FR-04, RL-FR-08, RL-FR-10, RL-FR-12, RL-FR-16; docs carry requirement IDs only.
