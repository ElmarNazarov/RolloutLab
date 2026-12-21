# gRPC contract example (RL-FR-15)

Fictional `shop.v1.Orders` service in three versions, used by the tests of the built-in gRPC
contract adapter. Copy this folder into a project as `grpc/` (the contract files name their
sources below `grpc/proto/...`) and list `grpc/contracts/*.yaml` in the project's `contracts`.

- `proto/v1`: the deployed contract.
- `proto/v2`: wire-breaking: `Order.qty` is renumbered, enum value `SHIPPED` is removed without
  reserving its number, and the `CancelOrder` RPC is added (mixed-window).
- `proto/v2-compatible`: additive only (a new response field).

A contract with `contractKind: grpc` names its source with `format: proto` (an entry file; imports
resolve below `root`, `google/protobuf/*` is built in) or `format: protoset` (a binary
FileDescriptorSet produced with `protoc --include_imports --descriptor_set_out`).
