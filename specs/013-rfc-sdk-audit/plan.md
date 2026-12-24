# Plan — 013 RFCs, SDK/OpenAPI conformance, MCP App, audit scope

1. RFCs 0001–0004 (deviations) and 0005 (SD-01 packet) with an RFC index, now kept in the internal
   repository;
   `docs/adr/0009-operator-without-controller-runtime.md`; `internal/compiler/irreversible_test.go`
   for every clause of the rule.
2. `internal/api/openapi.yaml` and `schemas/result/campaign-result.v1.schema.json`: document Gate,
   Summary, Approvable, MissingInput, Event, ServiceToken and the result arrays;
   `internal/campaign/pipeline.go`: stored arrays never null; `sdk/python/src/rolloutlab/types.py`
   and `sdk/typescript/src/types.ts` aligned.
3. Tests: `sdk/python/tests/test_openapi_conformance.py`, `sdk/typescript/test/openapi-conformance.test.ts`,
   `internal/campaign/result_schema_test.go`.
4. `internal/mcpserver`: `evidenceapp.go`, `evidence-viewer.html`, registration in `mcpserver.go`;
   `evidenceapp_test.go`.
5. Security: `internal/plugins/plugins.go` reads through `os.Root` with a bound
   (`rootread_test.go`); `deploy/helm/rolloutlab/templates/operator.yaml` Role reduced; npm upgrades in
   `apps/web` and `sdk/typescript`; CI job `audit` in `.github/workflows/ci.yml`;
   `docs/security/audit-scope.md`, `docs/security/internal-review-2026-12.md`.
6. CI and docs: CHANGELOG, compatibility, `docs/guides/mcp.md`, traceability (SD-01, SD-04, SD-10,
   RL-NFR-19).

Failure model: SDK drift or an uncovered operation fails the SDK test jobs; a vulnerable dependency
fails CI job `audit`; a plugin read outside its root is refused; an advisory or undecided gate is
never shown as a pass by the MCP tools; an RFC without an owner decision stays Proposed.
