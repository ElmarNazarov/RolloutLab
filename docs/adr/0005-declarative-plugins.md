# 0005 Declarative plugins, no plugin code execution

Status: accepted (RL-FR-33, RL-T-28)

**Context.** The specification requires pinned, licensed, capability-declared plugins with a
contract suite, and forbids arbitrary code execution and message-triggered installation.

**Decision.** Plugin v1 is data only: a schema-validated manifest plus conformance cases. The first
contract, `migration-adapter/v1`, rewrites tool-specific migration files to SQL using RE2 line
rules, rollback prefixes and literal placeholders. Install is a local administrator command;
activation is a per-project digest pin; every load re-hashes the tree.

**Consequences.** No sandbox is needed because no plugin code runs; the expressiveness is limited
to what the declarative rules can express. Runtime and contract adapters remain built in until a
sandboxed execution model is designed (future ADR).

**Alternatives.** WebAssembly plugins (needs a capability-based sandbox and resource quotas; deferred).
