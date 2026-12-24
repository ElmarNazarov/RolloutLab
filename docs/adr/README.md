# Architecture decision records

Format: context, decision, consequences, alternatives considered. Status `accepted` means accepted
by the implementer; the owner's approval is tracked under SD-01. On 2026-12-24 the owner confirmed ADR 0010
explicitly and ADRs 0003, 0004, 0006 and 0009 through RFCs 0001-0004 (decisions recorded by the AI assistant (Claude Code session, 2026-12-24) on the owner's explicit delegation).

| ADR | Title |
|---|---|
| [0001](0001-planner-as-isolated-rust-process.md) | Planner as an isolated Rust process with a JSON contract |
| [0002](0002-docker-engine-lab-with-internal-networks.md) | Lab on the Docker Engine API with internal networks |
| [0003](0003-durable-campaigns-without-workflow-engine.md) | Durable campaigns on the metadata store, no workflow engine |
| [0004](0004-builtin-finite-solver-with-smtlib-export.md) | Built-in finite solver, SMT-LIB export, optional external solver |
| [0005](0005-declarative-plugins.md) | Declarative plugins, no plugin code execution |
| [0006](0006-minimal-web-stack.md) | Minimal web stack |
| [0007](0007-unprivileged-network-delay-proxy.md) | Unprivileged network delay proxy instead of tc/netem |
| [0008](0008-kafka-avro-and-memcached-lab-clients.md) | Kafka, Avro and Memcached clients in the lab driver |
| [0009](0009-operator-without-controller-runtime.md) | Kubernetes operator without controller-runtime |
| [0010](0010-local-spec-kit-templates.md) | Spec Kit folder conventions with local versioned templates |
