# Feature folders

Each larger part of the product has a feature folder `specs/NNN-short-name/` (technical specification §16.3 (private), SD-03)
that is written before coding: `spec.md` (problem, requirement IDs, acceptance scenarios, deny and
edge cases, non-goals), `decisions.md` (clarified questions, reversible defaults, links to ADRs and
RFCs), `plan.md`, `checklist.md`, `tasks.md` (tasks `T-NNN-MM`, each with its requirement IDs,
files, tests and delivering PR) and `analyze.md` (consistency between spec, plan, tasks and code;
gaps and open assumptions). The folders follow the GitHub Spec Kit layout with local, versioned
templates: the internal Spec Kit templates (docs/adr/0010-local-spec-kit-templates.md).

Folders are living documents: a change of requirement is recorded in them and in
`docs/specifications/traceability.yaml`, which maps IDs to features, artifacts and tests; they never
replace the technical specification or the constitution (both private). Folders 009 to 017 were written after the
work was delivered (backfilled from the merged pull requests); each says so in its spec and analyze.

`just spec-check` runs `scripts/spec/check_features.py`: the six files exist, task IDs are unique
and well formed, every requirement ID exists in traceability.yaml, a done task names files and tests
that exist, and this index links every folder.

## Index

| Folder | Feature | Requirements | Written |
|---|---|---|---|
| [001](001-bundle-hardening/) | Bundle hardening: Windows key DACL, large source files | RL-FR-27, RL-FR-04, RL-FR-10, RL-T-02, RL-NFR-19 | before coding |
| [002](002-lab-faults/) | Lab faults: latency, stall, worker interruption | RL-FR-19, RL-FR-20, RL-FR-11, RL-T-18, RL-NFR-12 | before coding |
| [003](003-lab-events-cache/) | Lab events and caches: Kafka, RabbitMQ exchanges, Avro, Memcached | RL-FR-16, RL-FR-17, RL-T-15, RL-T-16, RL-FR-11, RL-NFR-12 | before coding |
| [004](004-cluster-lab/) | Kubernetes lab runner and kind end-to-end | RL-FR-35, RL-FR-11, RL-FR-19, RL-T-29, RL-NFR-10, RL-NFR-12 | before coding |
| [005](005-reference-apps/) | Go and NestJS reference apps, source surface | RL-FR-04, RL-FR-10, RL-FR-12, RL-FR-16, RL-FR-08, RL-FR-29 | before coding |
| [006](006-db-matrix/) | Database matrix: PostgreSQL 16/17, MySQL 8, Alembic, Flyway | RL-FR-11, RL-FR-13, RL-FR-14, RL-FR-04, RL-FR-20, RL-FR-35, RL-NFR-16 | before coding |
| [007](007-grpc-contracts/) | gRPC contract adapter | RL-FR-15, RL-FR-04, RL-FR-05, RL-FR-07, RL-FR-12, RL-FR-18 | before coding |
| [008](008-oss-scenarios/) | Real open-source scenarios | RL-NFR-06, RL-T-08, RL-T-23, RL-FR-06 | before coding |
| [009](009-reference-host-bench/) | Reference-host benchmark series | RL-NFR-02, RL-NFR-04 | backfilled |
| [010](010-cluster-lab-nodes/) | Dedicated lab nodes, node loss, retry | RL-FR-35, RL-NFR-12, RL-T-29 | backfilled |
| [011](011-ops-team-profile/) | Team profile operations: S3 CAS, PITR, migrations, support policy | RL-NFR-11, RL-NFR-20, RL-T-30 | backfilled |
| [012](012-observability-fairness/) | Metrics, fair queue, overload, alerts | RL-NFR-08 | backfilled |
| [013](013-rfc-sdk-audit/) | RFCs, SDK/OpenAPI conformance, MCP App, audit scope | SD-01, SD-04, SD-10, RL-FR-29, RL-FR-30, RL-NFR-19 | backfilled |
| [014](014-rolloutbench-lab/) | RolloutBench lab v1 | RL-NFR-05, RL-NFR-06, RL-T-08, RL-T-23 | backfilled |
| [015](015-release-supply-chain/) | Signed release, SBOM, provenance | RL-FR-36, SD-11, RL-NFR-19 | backfilled |
| [016](016-coverage/) | Statement and branch coverage | RL-NFR-17 | backfilled |
| [017](017-ir-determinism/) | Deterministic IR contract order | RL-NFR-05, RL-FR-10, RL-FR-07 | backfilled |

Traceability links: an entry lists its feature folders by name (`features: [004-cluster-lab]`) and
its tasks by their `T-NNN-MM` IDs (`tasks: [T-004-01]`). `scripts/spec/backfill_features.py` adds
the links from the spec titles and from the requirement IDs and tests each task row names;
`just spec-check` rejects links to folders or task IDs that do not exist.
