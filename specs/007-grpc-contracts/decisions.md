# Decisions

- D1 (D1 level, ADR-free): parser `github.com/bufbuild/protocompile` v0.14.1 (Apache-2.0, same licence as the
  repository) with `google.golang.org/protobuf` v1.36.12 (BSD-3-Clause). Pure Go, no protoc binary, no network.
- D2: gRPC import is built into the host, not a plugin: proto parsing is not expressible as the data-only
  `contract-adapter/v1` mapping, and running plugin code is not allowed (RL-FR-33). Formats `proto` and
  `protoset` are reserved for it.
- D3 (reversible): severities follow wire encoding, not source compatibility: a rename with the same number is
  compatible; type changes inside one wire encoding are `lossy`, not compatible, because mixed traffic flows
  both ways and values may truncate. Removal with a reserved number is `lossy` (old readers see defaults).
- D4 (reversible): `mixed-window` findings (additions) are not planner violations: callers outside the release
  are not modelled and the default assumption is that callers adopt additions after the rollout. They stay in
  the inventory changes and are exercised in the lab with `caller: new`.
- D5: breaking findings are modelled as a queue-kind channel with old-shaped traffic present from the initial
  state and readable only by the old version; no planner change was needed and no drain can satisfy it, so the
  result is no plan rather than a plan that silently breaks old callers. Compatible and mixed-window verdicts
  add nothing to the model (no useless channel, no drain actions in plans).
- D6: IR mapping uses only approved contracts (RL-FR-05); unapproved non-compatible findings are coverage gaps.
- D8: the example service hand-encodes its three wire layouts with protowire and grpc-go's raw method
  handlers (no generated code, no protoc in the build); grpc.health.v1 comes from grpc-go. It is a separate Go
  module, so the product module does not depend on grpc-go. Runtime image `scratch`, user 65532.
- D7: the workload caller defaults to `old`: deployed clients are built against the old contract, which is the
  population a new replica must keep serving.
