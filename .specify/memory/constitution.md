# RolloutLab Constitution

Master revision: `docs/specifications/technical-specification.md` (Master Product Specification 1.0-draft, 20.11.2026).
Status: **draft — awaiting owner approval (gate SD-01)**. A draft is never treated as approved.

## Principles

1. **Contracts are the source of truth.** Expected behaviour comes from approved contracts and invariants,
   never from LLM text or accidental code. Anything not established is `UNKNOWN` / `BLOCKED`.
2. **AI proposes, deterministic components decide.** AI output is untrusted structured data with provenance.
   The deterministic executor, solver or a human (per policy) decides admissibility. Approvals are never bypassed.
3. **Contract-first.** REST, CLI, MCP, schemas, events, plugins and migration compatibility are specified
   before implementation. SDKs are generated/validated from the versioned OpenAPI document.
4. **Test-first** for algorithms, security checks, state machines, data integrity and bug fixes
   (Red → Green → Refactor). Throwaway spikes are labelled and never promoted without review.
5. **Reproducibility.** Immutable sources, inputs, seeds, versions and digests; offline replay where certified.
   Measured results are kept separate from predictions.
6. **Privacy and security by default.** Least privilege; no secrets in prompts, telemetry, artifacts, source
   or fixtures. Project isolation, egress control, side-effect control and quotas are on by default.
7. **No infrastructure for the sake of a technology list.** ADRs record measured need, constraints and trade-offs.
8. **Open source hygiene.** Reproducible install, clear contracts, licensed sample data, docs, no dependency on
   someone else's pet project.
9. **Honesty.** No fabricated approvals, tuned thresholds, hidden scope changes, silently ignored errors, or
   hypotheses presented as facts. There is no global "safe" verdict.
10. **Human acceptance.** The maintainer owns acceptance criteria; CI and agents never imitate independent
    human approval.

## Decision levels

- **D0** local reversible details — developer decides.
- **D1** technical architecture — spike, benchmark, ADR, review.
- **D2** access rights, purchases/publication, licence, cloud transfer of confidential material, security changes,
  lowering mandatory scope/thresholds — owner approval only.
- **D3** proven blocker — documented evidence and options.
