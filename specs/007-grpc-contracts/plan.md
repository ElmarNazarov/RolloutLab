# Plan

1. `internal/grpcwire`: normalised model, `Diff` and `Worst` (table-driven tests first), `ParseProto`
   (protocompile, reader-only imports, well-known types built in, file cap), `ParseDescriptorSet`,
   descriptor export and a unary codec (dynamic messages, protojson).
2. `internal/releases`: `Contract.GRPC`, `ContractSource.Root`, built-in import in `importContracts` with an
   import digest over all files read; contract schema: `source.root`, grpc requires a proto/protoset source.
3. `internal/inventory`: `diffGRPC` adds api changes and `Inventory.RPC` (verdict, findings, approval).
4. `internal/compiler`: `modelRPC` maps approved breaking/lossy verdicts into channels/unknowns; gaps otherwise.
5. `internal/workload`: action kind `grpc` (schema fields `rpc`, `caller`, `expectCodes`, `intentionalCodes`),
   h2c lab client with the existing dial guard, status classification; `internal/rehearsal` wires codecs
   from the inventory's compared contracts.
6. Example `examples/grpc-contracts` (v1, breaking v2, compatible v2), compatibility matrix, traceability.

Failure model: parse or import errors are `INVALID_INPUT`; unknown or lossy wire changes never pass; a grpc
action that cannot be encoded or has no contract is `UNSUPPORTED`.
