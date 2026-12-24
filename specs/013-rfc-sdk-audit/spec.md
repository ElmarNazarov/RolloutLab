# 013 RFCs, SDK/OpenAPI conformance, MCP App, audit scope (SD-01, SD-04, SD-10, RL-FR-29, RL-FR-30, RL-NFR-19)

Backfilled after delivery from PR #24; SD-03 asks for this folder before coding.

## Problem

The implementation deviates from the technical specification (private) in four places (Temporal, Z3, the web stack,
controller-runtime) and makes two implementation clarifications the owner has not reviewed (the
§8.4 irreversibility rule, the §8.2 `enumerationIncomplete` gap). SD-10 asks for deviations to be
proposed as RFCs and SD-01 asks for owner approval of the technical specification and
constitution. The Python and
TypeScript SDKs were hand-written and could drift from the OpenAPI document and the result schema
(SD-04, RL-FR-29). The technical specification asks for an optional MCP App view of evidence (RL-FR-30). RL-NFR-19
asks for a security review; before PR #24 there was no audit scope, no dependency audit job and
open npm audit findings.

## Requirements

- SD-10: every deviation from the technical specification is an RFC (RFC 0001 to 0004, internal),
  status Proposed, with the affected specification text and an exact diff.
- SD-01: RFC 0005 is the review packet for the §8.4 irreversibility rule and the §8.2
  `enumerationIncomplete` gap (rules as implemented, examples, tests, specification wording); the owner
  decision itself is not part of the delivery.
- RL-FR-07, RL-FR-26: every clause of the irreversibility rule has a test.
- SD-04, RL-FR-29: SDK types are validated against the OpenAPI document and the result schema in
  both SDK test suites; every OpenAPI operation is covered by the client or excluded with a reason.
- RL-FR-30: read-only `view_evidence` MCP tool with bounded output, a text fallback and the static
  view `ui://rolloutlab/evidence-viewer.html`.
- RL-NFR-19, RL-FR-33, RL-FR-35: dependency upgrades, root-scoped and bounded plugin reads, reduced
  operator RBAC, CI job `audit`, audit scope and internal review documents.

## Acceptance scenarios

1. **Deviation RFCs.** Given a section of the technical specification that names a technology the
   implementation does not use, when a reader opens the RFC index (internal), then an RFC with
   status Proposed names the affected text, the change and the ADR it rests on; the technical
   specification is unchanged.
2. **SD-01 packet.** Given RFC 0005, when the owner reviews it, then each clause of the rule has an
   example and a test (`TestIrreversibilityRuleClauses`) and the requested decision is
   approve or reject.
3. **Operation coverage.** Given an OpenAPI operation that the SDK neither calls nor excludes with a
   reason, when the Python or TypeScript conformance test runs, then it fails.
4. **Type conformance.** Given an SDK type with a field missing from its schema, a type or enum
   difference or a required-ness difference, when the conformance test runs, then it fails.
5. **Arrays never null.** Given a stored campaign result, when it is serialized, then candidates,
   recovery, runs and coverage arrays are `[]`, never `null`.
6. **Evidence viewer.** Given a run, when an MCP client calls `view_evidence`, then it receives
   bounded structured evidence with a text fallback and a reference to the static view, which has a
   deny-by-default CSP, makes no requests, calls no tools and has no actions.
7. **Plugin reads.** Given a plugin manifest that points outside its root or at an oversized file,
   when it is loaded, then the read is refused.
8. **Audit job.** Given a known-vulnerable dependency, when CI job `audit` runs cargo audit, npm
   audit or pip-audit (pinned versions), then the job fails.

## Deny and edge cases

- An RFC never changes the technical specification by itself; status Proposed changes nothing until the owner decides.
- An excluded OpenAPI operation needs a reason; a missing exclusion is a failure, not a skip.
- `view_evidence` output is bounded; the view never fetches, never calls tools, never offers an action.
- A gate that is advisory or not decided is never shown as a pass (RL-FR-30 tests in
  `internal/mcpserver/mcpserver_test.go`).
- Plugin file reads go through `os.Root` and are bounded; paths and symlinks that leave the root are refused.

## Non-goals

- Approving the technical specification, the constitution or any RFC (owner action, SD-01).
- An independent security review (owner action; `docs/security/audit-scope.md` is the hand-over pack).
- Generating the SDKs from OpenAPI (they are validated, not generated).
- Testing the MCP App inside a specific MCP host.
