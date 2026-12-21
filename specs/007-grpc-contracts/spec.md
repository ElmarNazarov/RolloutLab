# 007 gRPC contracts (RL-FR-15, RL-FR-04, RL-FR-05, RL-FR-07, RL-FR-12, RL-FR-18)

Support matrix, API row: OpenAPI contracts were supported; gRPC was only an enum value of the
contract schema. This feature adds a built-in gRPC contract adapter.

## Scenarios

1. **Import.** A contract with `contractKind: grpc` names its source: `format: proto` (an entry
   `.proto` file of the release tree; imports resolve below `source.root`; `google/protobuf/*` is
   built in) or `format: protoset` (a binary FileDescriptorSet with all imports). The host parses it
   with a pure-Go compiler (no protoc, nothing executed, nothing fetched) into a normalised wire model:
   services, methods (input, output, streaming), messages (fields by number with kind, type name,
   label, real oneof; reserved numbers and names), enums (values, reserved, open/closed).
2. **Approval binds imports.** The contract digest binds every file the import read (entry and
   imports) and the importer identity, so editing an imported file needs a new approval (RL-FR-05).
3. **Wire compatibility.** For each service with an old and a new grpc contract in the release, the
   new contract is compared with the old one. Findings carry a rule, a severity, a subject and a detail:
   - `breaking` (old peers break against new replicas): service or RPC removed, streaming changed,
     field removed without reserving its number, field renumbered, type changed across wire encodings,
     singular/repeated change of non-numeric fields, `required` added or changed, a new field or enum
     value reusing a number the old contract reserved, enum value removed without reservation or renumbered;
   - `lossy` (decodable, may lose or reinterpret data; never a pass): type changed within a wire
     encoding (for example int32 to int64, string to bytes), singular/repeated change of numeric fields,
     oneof membership changed, field or enum value removed with its number reserved, reserved numbers
     released, enum open/closed changed, unresolved type, truncated diff;
   - `mixed-window` (new peers break against old replicas while both run): service, RPC or enum value added;
   - `compatible`: field added, field or enum value renamed with the same number.
   Request and response messages are compared structurally through every RPC (a renamed message with
   identical fields is compatible), recursively and cycle-safe; messages and enums present in both
   contracts under the same name are compared too.
4. **Change classes.** Every finding is an `api` change of the service with the new contract as source,
   like an OpenAPI route difference (RL-FR-04). One side without a grpc contract is `UNKNOWN`
   (`grpc:<service>`).
5. **Model.** With both contracts approved, a breaking verdict adds a model channel `grpc.<service>`
   whose old-shaped traffic no new replica reads: every state running the new version violates channel
   compatibility, so the planner returns no plan that keeps old callers working (RL-FR-07, RL-FR-09).
   A lossy verdict is an unknown fact about the new version (INCONCLUSIVE, never a pass). Unapproved
   contracts, unmodelled services and an unchanged image with a changed contract are coverage gaps.
6. **Lab workload.** A workload action of kind `grpc` makes a unary call (`rpc: <package.Service>/<Method>`,
   JSON body) to a version-directed replica over HTTP/2 without TLS, encoded and decoded with the
   contract the simulated caller is built against (`caller: old` by default, or `new`). Classification:
   codes in `expectCodes` (default `[0]`) are OK, `intentionalCodes` are intentional rejections,
   NOT_FOUND for an acknowledged id is a lost ack, UNKNOWN/DEADLINE_EXCEEDED/INTERNAL/UNAVAILABLE/DATA_LOSS
   are server errors, every other code (UNIMPLEMENTED included) is unexpected, a response the caller's
   contract cannot decode is a read mismatch. Acknowledged ids and read-after-write comparisons work as
   for HTTP actions.

7. **Readiness.** A gRPC-only service declares `rolloutlab.io/protocol: grpc` (Compose label) or a
   Kubernetes `readinessProbe.grpc`; its lab replicas are ready only when `grpc.health.v1.Health/Check`
   reports SERVING (no HTTP health path needed). Other protocol values are rejected as hostile topology.
8. **Example service.** `examples/grpc-contracts/app` is a grpc-go orders service (one source, wire layout
   v1, v2 or v2-compatible chosen at build time, stateless, non-root, `scratch` runtime, grpc.health.v1).

## Deny and edge cases

- grpc contract without source, with a non-built-in format, or with inline api/event/db/cache: `INVALID_INPUT`.
- An api/event contract naming `proto`/`protoset`: `INVALID_INPUT`; a plugin claiming those formats: `POLICY_DENIED`.
- Syntax error, missing or unresolved import, import outside the root, more than 64 files, a descriptor
  set lacking an imported file or not a FileDescriptorSet: `INVALID_INPUT` naming the contract.
- Import timeout 5 s; each file is limited by the declared-document limit.
- A grpc action without both contracts, with an RPC the caller's contract lacks, a streaming RPC or a
  body that does not fit the request message: `UNSUPPORTED` outcome, never OK.
- A replica that is not a gRPC server (non-200, HTTP/1 only, no `grpc-status`): transport error or unexpected.
- Only lab instance addresses are dialled; no proxy, no redirects (SD-05).

## Non-goals

- Streaming RPCs in the workload (streaming changes are classified only).
- gRPC-JSON transcoding, reflection-based discovery, compression, TLS to lab replicas.
- Inferring business semantics of a field change; semantic (non-wire) breaking rules such as JSON name changes.
