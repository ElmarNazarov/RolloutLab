# RolloutLab — полное техническое задание от нуля до GA

**Рабочее имя:** RolloutLab — Verified Release Strategy Compiler  
**Tagline:** Rehearse the transition, not just the target.  
**Редакция:** 1.0-draft · 20.11.2026; первая стабильная версия приложения определяется финальными воротами §18.  
**Лицензия:** Apache-2.0 (предложение; утвердить владельцем до публикации).  
**Модель:** standalone self-hostable OSS; Go control plane + Rust planner + Python AI + TypeScript web UI; CLI, SDK, REST, MCP, GitHub Actions, Kubernetes integration. Не зависит от BugClone, StateForensics и ContractLens.

## 0. Порядок чтения и результат

Документ фиксирует полный, конечный объём: §§1–5 product и требования; §§6–10 архитектура, модель, алгоритмы и интерфейсы; §§11–14 безопасность, эксплуатация, тесты и benchmark; §15 roadmap; §§16–18 SDD, common engineering contracts, финальная приёмка. Все RL-FR-01–36, RL-NFR-01–20, RL-T-01–30 и SD-01–12 обязательны. Конечный релиз не MVP. Build stages до GA не являются исключением обязательных функций. Числа производительности — targets, не измеренные результаты.

## 1. Проблема, рынок и продуктовая гипотеза

Релиз — переход между состояниями работающей распределённой системы, а не только проверка нового состояния. При rolling update старые и новые бинарники, новые миграции, очереди со старым payload, кэши и feature flags могут сосуществовать. Успех unit/E2E на конечной схеме ничего не говорит о каждом промежуточном переходе. Откат кода не откатывает уже совершённые миграции, потери данных, внешние эффекты или события, опубликованные новой версией.

**RolloutLab — компилятор стратегии релиза:** из двух зафиксированных ревизий, инфраструктурного описания, workload и согласованных инвариантов построить модель возможных переходов, предложить не только проверить вручную заданную стратегию, но и синтезировать альтернативы; реально развернуть выбранные пути в закрытой лаборатории; вернуть evidence-qualified план, counterexample, или честный blocked/unknown. Результат — Rollout Plan Bundle, включающий версии, шаги, guards, совместимость, recovery boundary, проверенные и непроверенные части. Не управляет production напрямую.

| Ближайший prior art | Подтверждённая общая область | Проверяемое отличие нашей гипотезы |
|---|---|---|
| RolloutProof https://github.com/SamudralaAjaykumarrr/rolloutproof | Mixed-version transition graph и safety invariants, counterexamples | Автоматическая генерация альтернативных последовательностей плюс реальные mixed-version workloads и тестирование восстановления |
| Upgrade Rehearsal https://github.com/mediocrates97/upgrade-rehearsal | Ранняя установка, данные, upgrade paths and assertions | Одновременная работа нескольких версий API, worker, БД и event producer/consumer во время перехода |
| Cutover https://github.com/josepha-mayo/cutover | SQL contracts old/new на одноразовой SQLite | Cross-service, PostgreSQL, queues, rollout guards, partial failures и workload |
| pgroll https://github.com/xataio/pgroll | Версионирование PostgreSQL схем, reverse migrations | Проверка целого release graph, может использовать предоставленный migration tool |
| Architecture Rehearsal https://github.com/justrunme/architecture-rehearsal | Pre-deploy architecture impact model и evidence | Реальное исполнение кандидатов и проверка бизнес-инвариантов |
| Argo Rollouts https://argo-rollouts.readthedocs.io/en/latest/best-practices/ | Progressive delivery; предписывает проверить совместимость приложения | RolloutLab — preflight lab, не замена rollout controller |

Нельзя утверждать отсутствие аналогов, научную оригинальность graph search/SMT или коммерческий спрос. Источники — публичные docs/README, не независимый benchmark. Этап 0: 5–10 интервью Platform/Backend engineers, минимум 3 воспроизводимых реальных OSS-сценария (с лицензиями) и сравнение с ближайшим подходом на одинаковых workloads. Go/no-go: найдите хотя бы один случай, где финальное состояние проходит, а переход/откат ломается; предложенный альтернативный путь должен реально пройти.

## 2. Scope, support matrix, non-goals

| Компонент | Mandatory final certified profile | Условия |
|---|---|---|
| Source | local checkout; GitHub/GitLab authorized repos; immutable old/new commit/images | Dockerfiles/compose/helm manifests supplied, no arbitrary guessed environment |
| Runtime | Docker Compose v2 for local single-project; Kubernetes Deployments and rolling updates, Jobs, Services, ConfigMap, controlled worker pools (kind reference + dedicated cluster) | No production kubeconfig; user-defined test namespace, no prod identity |
| App | generic HTTP service health/seed/workload hooks; reference FastAPI, Go HTTP, NestJS; workers consuming Kafka/RabbitMQ | no guarantee any arbitrary app; exact plan contract |
| DB | PostgreSQL 16/17 compatibility baseline; MySQL reference profile; Alembic, SQL migration (Flyway/liquibase via typed command adapters) | test DB only/approved synthetic; engine-specific DDL/transaction semantics |
| Messages | Kafka, RabbitMQ; typed schema evolution JSON/Avro profile, old payload corpus; Redis cache | explicit retention/consumer semantics; not global exactly-once |
| API | OpenAPI HTTP JSON, contract examples; generic typed gRPC adapter with provided proto/test contract | no universal inference of business semantics |
| Workload | deterministic HTTP, SQL read-only assertions, typed queue events, declared multi-actor flows; configurable load and scheduled fault tests | only authorized lab; no real payment/email/external calls |
| Planner | deterministic state graph, bounded search, SMT constraints, rollback/roll-forward guards | proof relative to modeled reachable states; unmodeled cases unknown |
| Delivery | signed plan bundle, machine-readable gate, CLI/MCP/REST/Python & TS SDK/Next.js; GitHub/GitLab CI integration | human decides production promotion, tool cannot apply to real cluster |
| AI | local OpenAI-compatible, optional OpenAI/Anthropic explicit model policy; deterministic provider-off workflow | AI proposes mapping & workload; actual verdict independent |

Explicit non-goals: generic disaster-recovery SaaS, deployment orchestrator for real systems, universal formal proof, scanning or stress-testing unauthorized services, arbitrary cloud resource provisioning, security bypasses, autogenerated executable shell from LLM, auto-change migrations/merge/publish, copying production secrets/logs. Workload limited; no guarantee future production performance. Non-rollout change classes (firmware, historic databases without authorized migration support, real third-party SaaS behavior) unsupported until RFC. UI shows exact tested paths, not blanket "safe".

## 3. Actors, state and usage scenarios

| Role | Permissions |
|---|---|
| Owner | project policies, source authorizations, roles, budgets, approval, retention |
| Developer | create release spec, import allowed commits, propose workloads, start/cancel lab jobs |
| Reviewer / Release engineer | approve test profiles, evidence, time/cost limits and proposed plan; no automatic real deploy |
| Operator | worker health, leases, queue and storage; not automatic access to raw evidence |
| Service principal | scoped CLI/MCP/CI; read/result only unless scoped start grant |

S1: candidate PR drops email column; old API still serves old schema. Analyze imports old/new, mapping reads, migrations, rollout surge. Static candidate fails state invariant, actual sandbox demonstrates old worker reading removed field. Alternative expanded migration preserving column is only an approved candidate if provided; never fabricate safe patch. S2: one event consumer accepts two schema versions; test pending old events plus new producers and duplicate delivery. S3: backfill partially fails; test restart after checkpoint and service rollback if still compatible. S4: application rollback after contract migration: verify old code on new database; if incompatible, mark NO_SAFE_ROLLBACK and suggest tested forward-fix/restore (backup restore cannot guarantee retention of intervening accepted writes). S5: new release works on fresh fixture but older data contains nulls; generate old schema seed with approved constraints; gate fails with exact row class. S6: test dependency API serves old/new clients. S7: source insufficient; no image/migration/contract -> WAITING_INPUT or UNKNOWN; minimal next info. S8: enable AI suggestions, review before any permitted work; replay verification from exact plan without AI. S9: PR status update is opt-in signed integration; default read-only summary artifact. S10: team quota and concurrency; job canceled/lease expires cleanup, no host leak.

### UX screens

Project/dashboard reports runs, scopes and source fingerprints; Release Builder compares commits/images and manifests, fixture and workload specs, required approvals; Dependency Graph distinct evidence vs hypothesized edges; Timeline shows intermediate state and replica count, schema stage, flag, queue generations; Plan matrix tested/unknown/rejected/counterexample and rollback boundary; Evidence Explorer request/acknowledged state/invariant/diff/logs and exact test commands; Recovery Lab compare rollback/forward/resume/rebuild per checkpoint; Export and CI show signed manifest, gate reason and scope, never green for unknown; Integrations/settings scopes/read credentials/budgets; Ops queue+worker audit. Status progress/cancel, read-only role, empty/blocked, keyboard and screen reader support, English-first + Russian final UI, docs English.

## 4. Functional requirements (mandatory)

| ID | Requirement | Acceptance criterion |
|---|---|---|
| RL-FR-01 | Project/auth/policy | cross-project request returns deny; scope revocation applies to downloads |
| RL-FR-02 | Immutable release inputs | old/new image digests, commit hashes, manifest and schema digests stored before run |
| RL-FR-03 | Parse topology | discover services, dependencies, health and owner; missing edge provenance UNKNOWN |
| RL-FR-04 | Change classifier | DB/API/event/config/cache/flag/replica/worker changes structurally labeled with source link |
| RL-FR-05 | Contract registry | approved versioned API/event/DB and business invariants; model suggestions unapproved |
| RL-FR-06 | Data profiles | synthetic old/new fixture generation, constraints, edge classes; no source mutation |
| RL-FR-07 | Transition IR | canonical states/transitions and guards, version/schema combinations represented |
| RL-FR-08 | Candidate synthesis | propose multiple topologically valid orders with constraints and priorities; no blind factorial enumeration |
| RL-FR-09 | Model-checking bounds | bounded state search emits counterexample or model-qualified result; timeout unknown |
| RL-FR-10 | Evidence provenance | every edge or verdict references source/model/test; observed and inferred explicit |
| RL-FR-11 | Sandbox provision | exact source images/configs, isolated state and test mounts, verified health |
| RL-FR-12 | Mixed-version execution | old/new replicas/workers concurrently handle defined route/queue workload |
| RL-FR-13 | Migration phase execution | transactional and nontransactional step guards, checkpoint resume/abort; no prod effects |
| RL-FR-14 | Backfill validation | compare logical invariants pre/post, old data survives, repeat safe or blocked |
| RL-FR-15 | API compatibility | old/new producer/consumer matrix with expected allowed/rejected payloads |
| RL-FR-16 | Event compatibility | old/new versioned payloads, duplicates/out-of-order only where allowed, pending queue handling |
| RL-FR-17 | Cache/flag scenarios | compatibility when old cache entries/config coexist; controlled invalidation |
| RL-FR-18 | Workload compiler | typed actions and expected results, deterministic seeds, bounded rate/schedule |
| RL-FR-19 | Fault injection | lab-only crash/delay/timeout/partial backfill/worker interruption, recorded controls |
| RL-FR-20 | Data integrity oracle | acknowledged writes, uniqueness, referential integrity and approved business invariants |
| RL-FR-21 | Availability observations | request outcomes, limited p95/latency, readiness and queue lag at each phase; no SLA promise |
| RL-FR-22 | Recovery boundary | classify rollback, forward, restore, manual/unknown at checkpoints using real experiments |
| RL-FR-23 | Rollback test | old versions run after new writes; no claim lossless reset if later committed data lost |
| RL-FR-24 | Counterexample reduction | minimize failing path/actions with invariant, preserve matching failure |
| RL-FR-25 | Verified candidate selection | only tested guards+invariants select plan; no verified plan if all fail/limited |
| RL-FR-26 | Plan synthesis and explanation | propose allowed alternate transition path + required code/DDL changes requiring approval |
| RL-FR-27 | Reproducible bundle | signed manifest and tests+inputs+evidence+digests; fresh replay without model |
| RL-FR-28 | CI integration | GitHub/GitLab signed/scoped; configurable fail/unknown gate, report links |
| RL-FR-29 | CLI/REST/SDK | typed job handles, cancel, status, replay and explanations use common auth |
| RL-FR-30 | MCP | read risk/matrix/evidence, request/inspect rehearsal, replay; approval enforced server side |
| RL-FR-31 | Web UI | builders/graph/timeline/recovery/bundle/roles/audit usable with keyboard |
| RL-FR-32 | AI planner | structured hypotheses/contracts/action candidates, evidence source references, budget consent and provider-off |
| RL-FR-33 | Extension SDK | runtime/migration/contract adapters with conformance, trusted installation and typed capabilities |
| RL-FR-34 | Operational recovery | worker loss, backpressure, orphan cleanup, artifact deletion, backup restore |
| RL-FR-35 | Team and cluster deployment | OIDC/RBAC/scoped identities, Helm and dedicated runner, quotas and isolation |
| RL-FR-36 | Public OSS release | all certified profiles, benchmark, clean host install, docs, signed distributions and maintenance policy |

## 5. Nonfunctional requirements

| ID | Target / check |
|---|---|
| RL-NFR-01 | Default campaign 30 min wall, 20 candidate plans, 100 transitions per model path, 2 concurrent lab environments; per-project hard caps |
| RL-NFR-02 | Graph planner: on reference 8 vCPU/32GiB, p95 ≤5s for 1k modeled states and 10k edges benchmark; budget larger graphs and report pruning |
| RL-NFR-03 | No unbounded combinations: bounded state count, path depth, solver timeout (default 5s per query), memory cap |
| RL-NFR-04 | Reference small cached lab setup median ≤5 min; cold pulls/build measured separately |
| RL-NFR-05 | Plan replay acceptance identical verdict/conditions ≥95% verified curated paths, 100% published demos |
| RL-NFR-06 | Zero false VERIFIED/TESTED_PASS on known negative fixture suite; uncertainty not pass |
| RL-NFR-07 | API metadata read p95 ≤500ms at 50 concurrent clients, artifact transfer separate |
| RL-NFR-08 | 20 small admitted jobs on documented cluster, fair queue and overload returns budget status, measure not promise |
| RL-NFR-09 | Durable metadata progression, idempotent logical step/outbox, no duplicate accepted plan with retry |
| RL-NFR-10 | Lost worker recover or requeue ≤5 min, cleanup all terminal runs, lease constraints |
| RL-NFR-11 | Reference backup RPO≤15m/RTO≤2h persistent profile and restore drill |
| RL-NFR-12 | No unauthorized writes, egress, privileged guest or project crossover in security fixtures |
| RL-NFR-13 | No raw secrets/PII in model prompts, telemetry, exports; redacted canary tests |
| RL-NFR-14 | Immutable manifests, image checksum, signed exports/CI provenance; unknown signatures deny import per policy |
| RL-NFR-15 | Local offline replay using cached images+data without provider calls |
| RL-NFR-16 | Explicit compatibility matrix with exact versions, migrations and change log |
| RL-NFR-17 | ≥85% branch-aware coverage target for critical control/policy/planner logic, property/negative tests mandatory |
| RL-NFR-18 | Accessibility keyboard flows and reduced-motion, readable semantic status, English+Russian UI |
| RL-NFR-19 | Zero unresolved critical/high security findings in supported profiles, dependency licensing audited |
| RL-NFR-20 | Install/upgrade/restore/read-only evidence flow from public docs observed at clean host |

## 6. Architecture and technology choices

Use modular monorepo and simple deployment profile; do not invent distinct microservices for every class. Go stable (pinned stage 0) + chi/net/http, pgx, sqlc (typed queries), Goose metadata migrations, OpenAPI generated types. Go owns authorization/jobs/metadata and runtimes; Go controller-runtime for Kubernetes operator, no cluster rights to Python or planner. Rust edition 2024 candidate stable, serde, petgraph, proptest, rayon bounded; use deterministic graph/IR library behind versioned JSON interface (no shell/direct network). Z3 via isolated solver helper with time/memory limits; finite model and constraints, solver proofs not equivalent to runtime tests. Python ≥3.12 baseline, Pydantic structured hypotheses, provider-agnostic model (local endpoint / approved external), no autonomous shell. Temporal SDK Go for durable jobs + PostgreSQL metadata, CAS local/S3. Next.js/React TS, Tailwind, TanStack Query, React Flow for dependency/time graph, no agent executing from browser. Go Cobra CLI, official MCP Go SDK stable line (if absent compatible pinned adapter with documented ADR), Python/TS SDK generated from OpenAPI; no required provider account. Docker/Compose, Kind and dedicated Kubernetes execution, Helm. OTel/OTLP traces, Prometheus/Grafana example, k6 for bounded workloads, PostgreSQL/Redis/Kafka/RabbitMQ fixture profiles. GitHub Actions/CI, golangci-lint, go test, Rust cargo fmt/clippy/test, Python pytest/Ruff/mypy, Playwright/Vitest, Syft or equivalent SBOM, cosign/sign release. Exact patch versions pin after smoke in stage 0; never floating latest.

```mermaid
flowchart LR
  UI[UI / CLI / MCP / CI] --> API[Go control plane]
  API --> PG[(Metadata PostgreSQL)]
  API --> T[Temporal workflow]
  T --> AI[Bounded Python hypothesis planner]
  T --> R[Rust state graph / SMT]
  T --> L[Trusted launcher]
  L --> S[Isolated old/new lab]
  S --> W[Workload and oracle runner]
  W --> E[Sanitized evidence collector]
  E --> CAS[(Artifact CAS)]
  T --> G[Deterministic result / bundle]
  G --> CAS
  G --> API
```

Trust: raw repos/manifests/guest response untrusted. Control plane authorizes and validates immutable ReleaseSpec. Compiler IR is pure (no execution); launcher separate service with scoped safe manifests; sandbox cannot call control/solver with creds. Workload runner only allowlisted lab endpoints. Provider sees sanitized snippets/spec after opt-in; never target creds. User approval and CI integration separate from execution. Dedicated native target workers not required (web/HTTP/queue only).

Component interfaces: Importer.Discover(sourceRef, scopedCredRef)→Inventory/Errors; Planner.Enumerate(IR, constraints, budget, seed)→CandidatePlans+PruningLog; Launcher.Create(ValidatedLabManifest, lease)→SandboxHandle; Workload.Execute(step, fixtures, sandbox, policy)→StepObservation; Oracle.Evaluate(expectedVersionedInvariant, observation)→TypedVerdict; Recorder.PutSanitized(bytes, class)→ArtifactRef; Recovery.Try(checkpoint, recoveryAction)→RecoveryEvidence; Bundle.Export(VerifiedPlan, evidence, policy)→Digest/blocked. Every side effect call idempotency key, deadline, capability check. No arbitrary command string from AI.

## 7. Data model and contracts

PostgreSQL tables (UUID project-scoped IDs, created/updated timestamps, immutable revisions, FK restrict/cascade explicit; indexes by project/status/time/hash). 
- projects, membership, service_principals, policies(version, JSON hash), integration_refs, approvals(resource/action/digest/expiry/reviewer)
- source_revisions(commit,image digest,manifest hashes), inventories(revisions,service endpoints, observed edges), contract_versions(kind,owner,version,schema_ref,provenance,approval)
- release_specs(old/new refs, policy, workload, invariant sets, budget, immutable digest), graph_artifacts(model+proof scope), candidates(path hash, score, plan ref), campaigns(state, seed, idempotency key)
- candidate_runs(campaign, candidate, profile, lease, phase), transition_attempts(sequence,state hash, input/obs artifacts, status, idempotency), invariant_results(rule version, observed value ref, verdict)
- recovery_trials(checkpoint, action, acknowledged ledger, verdict), counterexamples(signature, path ref, source evidence, replay ids), plan_bundles(digest, signed scope, candidate, verification snapshot, expiry)
- artifact_refs(classification, size, ACL, CAS digest, retention), worker_leases, quota_usage, outbox, webhook_receipts, audit_events. Unique key campaign/candidate/logical op. Avoid storing raw guest secrets; stream large evidence into CAS. Project ID on all entities; RLS optional defense-in-depth but API auth mandatory.

ReleaseSpec v1 (illustrative fixture, not executable before validation):
```yaml
apiVersion: rolloutlab.io/v1
project: demo-order
old: {commit: oldCommitSha, imageDigestRef: api-v1}
new: {commit: newCommitSha, imageDigestRef: api-v2}
topologyRef: inventory-001
runtime: compose-pg-kafka
services: [api, fulfillment-worker]
migrations:
  - id: expand_orders
    phase: expand
    approvedRecipeRef: migration-01
  - id: populate_shipping_status
    phase: backfill
    approvedRecipeRef: migration-02
  - id: remove_old_status
    phase: contract
    approvedRecipeRef: migration-03
contracts: [orders-api-v1, orders-api-v2, shipping-event-v1, shipping-event-v2]
workloadRef: warehouse-flow-v1
invariants: [acknowledged-writes-preserved-v1, no-duplicate-shipment-v1]
policyRef: test-only-v1
budget: {maxPlans: 20, maxStates: 10000, maxWallSeconds: 1800, parallelLabs: 2}
seed: 10482
```

IR state (canonical sorted hashes): service version/replica distribution, readiness, DB schema version, completed backfill checkpoints, flags/config generation, producer/consumer contracts, abstract pending event classes, cache generation, acknowledged ledger digest, current operation and irreversible-barrier flag. Use two levels: abstract model of finite generations (not raw DB), observed concrete evidence for actual run; do not silently equate. Transition = change action, ready preconditions, effect summary, pre/post invariant refs, compensation candidate(s), guards on active versions/queue drain/data completeness, resource and duration estimates, provenance. Invariant schema: id/version, approved source, domain (service/data/message/availability/recovery), observation method allowlist, precondition AST, expected predicate, tolerance/time window; evaluate only applicable observations. WorkloadSpec: approved actor types, requests/event types, fixture references, deterministic seed and bounded counts/rate, expected ack, business invariants and cleanup strategy. PlanSpec: spec hash, candidate ID, selected ordered/partial ordered actions, actual tested schedule(s), guards, model assumptions, tested/untested combinations, recovery trials per checkpoint, stop reasons, exact environment digests. Unknown edge cannot be promoted via assumption without review.

Campaign process: DRAFT→VALIDATING→WAITING_APPROVAL/WAITING_INPUT→QUEUED→MODELING→PLANNING→PROVISIONING→REHEARSING→RECOVERY_TESTING→VERIFYING→PACKAGING→COMPLETED. Side BUDGET_EXHAUSTED, POLICY_DENIED, FAILED, CANCELLING/CANCELLED, RETRYING. Terminal immutable, replay new id; leftover cleanup. Verdict separate: MODEL_UNSAFE (bounded model counterexample), OBSERVED_UNSAFE (actual matching invariant failure), TESTED_PASS (tested candidate/guards/profile only), INCONCLUSIVE/UNSUPPORTED, MODEL_ONLY (no actual experiments), NO_TESTED_PLAN. Distinguish baseline unhealthy INFRA_ERROR; per recovery verdict ROLLBACK_TESTED, FORWARD_TESTED, RESTORE_TESTED_WITH_DECLARED_LOSS, UNSAFE, UNKNOWN. No global "safe".

## 8. Algorithms and execution semantics

### 8.1. Inventory and AI assistance
Read only authorized source and supplied manifests. Extract Compose/K8s service inventory, image/digests, database migration AST, API/proto/event schema changes and observed traces when explicitly allowed. Identify consumers of fields via AST/static queries and reviewed dependency maps; dynamic SQL/reflection may be unknown; source references path@commit+line/contract. Candidate dependency evidence type declared/static/observed/hypothesized. AI uses structured schema (suggested edges/actions/invariants with evidence, missing inputs, confidence as category). User approves business semantics and any additional test command/recipe. No model certainty as proof; all deterministic mode available.

### 8.2. Plan generation and bounded checking
Build action graph: required actions include schema expand, compat reader/writer deployments, event version bridges, backfill verification, drain old replicas and old message classes, flag switch, contract removal only after guards. Constraint model models ready/active version combinations, required availability, schema availability, read/write compatibility, partial failure checkpoints, drain and acknowledgement. Typed transition reducer and SMT test consistency. Topologically explore only applicable enabled actions; canonical state hash memoization and partial-order pruning only where operations proven commute; otherwise retain order possibilities. Rank feasible candidates lexicographic: irreversible barriers latest, expected data risk, downtime and complexity, then experimental cost. Use deterministic seed for ties. Search beam/path budget default maximum 20 candidate concrete runs/10k abstract states, max 100 transitions, SAT query timeout 5s. Unmodeled states, unproven independence, ignored order, solver timeout report coverage gaps; no false all-states proven. Counterexample can include shortest guard violation in explored graph; not guarantee global minimal. Alternatives requiring nonexistent compatible binary/schema are CODE_CHANGE_REQUIRED proposal, not executable safe action; user supplies/reviews changes; recompile and rerun.
```
frontier = [initial_state]
while frontier and model_budget.available:
  state,path = pop_ranked(frontier)
  for action in approved_transition_catalog:
    if preconditions_hold(state,action):
      successor = canonical_transition(state,action)
      verdict = check_applicable_constraints(successor)
      if violation: record_model_counterexample(path + action)
      elif unknown: record_coverage_gap(...)
      else: enqueue_if_not_seen(successor, path + action)
rank_goal_paths()
for path in candidates_within_run_budget:
  lab = provision_from_old_revision(synthetic_fixture)
  for step in path:
    apply_checked_lab_transition(step)
    observe_mixed_version_workload_and_oracle()
    checkpoint_and_verify_guards()
    if violation: retain_real_counterexample_and_stop()
  try_recovery_at_approved_checkpoints()
  record_qualified_result()
```
Candidate selection only among tested plans meeting required guards and recovery policy. Return no tested plan if none, with evidence; do not manufacture answer. Model proof and actual lab evidence separate.

### 8.3. Real execution
Provision clean old version with fixture representative of historical edge cases. Health, schema, seed constraints and approved old workload verified before deployment. For each step, track active replica versions/readiness; route to each intended version rather than only aggregate service, using lab route hints and worker versions. Hold mixed window to execute acknowledged writes/read-after-write and compatibility checks. For schema, inspect transactional boundaries; partial DDL/backfill effects explicit; retry only idempotent action, validate backfill completeness and no unexpected lost/duplicated acknowledged writes. APIs compare semantic contract and version tolerances, not just status. Queues use synthetic IDs and control of eligible schedule; consumer groups and ack/outbox semantics observed; verify replay/duplicate behavior and lag. Fault injection narrowly scoped on approved lab components, bounded time; health failures classified separately; deterministic event schedule only within declared control. Compare service downtime/latency under declared load; cannot extrapolate to production.

### 8.4. Recovery/rollback
At chosen checkpoints clone/rebuild lab state from authorized synthetic snapshot and replay accepted writes. Separately test (a) rollback binaries with evolved DB/events unchanged, (b) safe reverse migrations only approved and supported, (c) forward fix, (d) restore to earlier snapshot with explicitly quantified intervening acknowledged write loss and recovery plan. Never call restoration lossless without evidenced reconstruction. Determine last checkpoint where policy-mandated recovery passes; later irreversible boundary explicit. Queue/third-party stubs and feature flag state included. Compare canonical logical state, acknowledged ID set, domain invariants and read paths; checksum alone not enough. A plan can be TESTED_PASS with no rollback if policy explicitly permits and user approves forward-only risk; otherwise blocked. Unknown tests block strict gate.

Irreversibility rule (implementation clarification, RL-FR-07, RL-FR-26; awaiting owner approval, SD-01). A migration is an irreversible barrier if (1) it removes anything (dropped columns, tables or other features: a down script cannot bring the data back), or (2) it has no approved rollback and backfills into a column that existed before the release (it overwrites pre-existing data), or (3) it has no approved rollback, uses an opaque adapter (a command adapter whose kind is neither `sql` nor `backfill`) and declares no analysable effects (its inventory view yields no adds and no removes, so its structural effect is unknown; conservatively a barrier). An opaque adapter with no approved rollback whose inventory view yields adds only (for example a plugin adapter whose SQL view adds a column) is treated like an additive change and stays reversible. Additive changes and backfills into columns created by the same release stay reversible. A migration with non-empty `removes` cannot declare `irreversible: false`: IR validation (`validate()`) rejects it as invalid input, and the IR JSON Schema rejects it too. A destructive or unparsed down script is never `ROLLBACK_TESTED`.

Planner coverage gap `enumerationIncomplete` (subject `candidates`; implementation clarification; awaiting owner approval, SD-01): emitted when a goal state is reachable in the explored graph under every constraint and policy but no candidate survived enumeration (budget, candidate cap or policy pruning). The model verdict is then `INCONCLUSIVE`, never `NO_MODEL_PLAN`, and the gap detail states the expansions, budget exhaustion, cap hit and policy pruning counts.

### 8.5. Verification bundle and replay
Minimum for TESTED_PASS selected plan: fresh actual lab two matching passes with exact workload+seed+versions/migration checks, positive and negative known control; all mandatory invariants/guards pass, required recovery checkpoint experiments pass; explain any allowed noncritical untested path and scope. Negative scenario tests confirm detection of intentionally broken old/new schema. Independent duplicate runs for observed failure signature, mismatch classified flaky/inconclusive; no generic error accepted. Reduction removes candidate steps/inputs only if preconditions remain meaningful and exact violation persists; budget exhaustion best-found. Bundle contains manifest.json, state-graph.json, plan.yaml, profile+image locks, commits/source refs (licensed only), fixture & workloads, invariant schemas, transition+recovery observations, counterexample if relevant, summary and signature/checksums, README. No customer secrets; signed hash binds scope. Import validates manifests before execution, replay requires compatible isolated runtime and local pinned caches; original bundle scripts untrusted and not directly executed. Model not required to replay fixed plan.

## 9. Public interfaces

Base /v1 per §17. Endpoints all project-scoped:
- POST/GET /projects; /projects/{id}/members, /policies, /sources, /integrations
- POST /projects/{id}/releases, GET /releases/{id}; POST /releases/{id}/validate
- POST /releases/{id}/campaigns; GET /campaigns/{id}, /campaigns/{id}/events (SSE), /graph, /candidates, /coverage, /results
- POST /campaigns/{id}/cancel, /campaigns/{id}/resume, /campaigns/{id}/approvals; GET /candidates/{id}/steps, /recovery, /evidence
- POST /candidates/{id}/recovery-trials; POST /candidates/{id}/bundle; GET /bundles/{id}, /manifest, /download; POST /bundles/{id}/replay
- GET /capabilities, /worker-pools; scoped operator status; POST approved webhook receiver. No deploy endpoint in GA.

CLI: `rolloutlab init`, `doctor`, `release inspect --spec release.yaml`, `plan --release id`, `rehearse --spec release.yaml`, `status id`, `matrix id`, `recover-check id --checkpoint n`, `cancel id`, `export id`, `inspect bundle.zip`, `replay bundle.zip`, `gate id --policy strict`. JSON and human outputs; gate exit 3 observed/model unsafe under configured strict decision, 4 unknown/no tested plan, 5 infra; approved CI policy never silently treats unknown as pass. 
MCP tools get_release_diff, propose_rollout_plan, start_rehearsal, get_run_status, list_candidates, get_counterexample, get_recovery_boundary, export_verified_plan, replay_plan, cancel_rehearsal. Tools bounded response, project_id+run_id, requested effect lab only, approvals; resource URIs rolloutlab://project/{id}/run/{id}/summary etc validated. No real Kubernetes apply. SDK typed Python/TS examples (create spec→job→await→matrix→gate). CI PR review shows exact plan hash/diff; webhook dedup; optional publication only authorized. Operator CR RehearsalRun references release/spec hash and policy; status job ID and evidence digest, operator minimal cluster rights limited lab namespaces, cannot use user-supplied API server URL.

## 10. Monorepo and packaging

```text
rolloutlab/
  cmd/rolloutlab, cmd/api, cmd/worker, cmd/operator, cmd/mcp
  internal/{auth,projects,inventory,contracts,releases,jobs,policy,launcher,workload,oracle,recovery,storage,integrations}
  crates/{ir,planner,trace-reducer,solver-protocol}
  ai/{provider,schemas,extraction,suggestions}
  apps/web; sdk/{python,typescript}; schemas/{release,ir,plan,workload,invariant,result,bundle}
  adapters/{compose,kubernetes,postgres,mysql,migrations,http,grpc,kafka,rabbitmq,redis}
  examples/{warehouse,api-gateway,events,nonrollback}
  benchmarks/; tests/{unit,contract,integration,e2e,security,recovery}
  deploy/{compose,helm,kind}; docs/{specifications,adr,guides,security,benchmarks}; specs/; .specify/; AGENTS.md
  .github/{workflows,ISSUE_TEMPLATE}; justfile; go.mod; Cargo.lock; uv.lock; pnpm-lock.yaml
```
No unnecessary empty modules. Go single CLI binary release Linux/macOS/Windows with profiles conditioned on Docker/cluster availability; pure Rust engine bundled platform builds; OCI images separate control plane, executor, optional AI worker; helm chart + Compose; SDK packages. Local guest launcher only trusted local repo; teams hardened runtime. Primary exact certification Linux x86_64, macOS arm64 and Windows via Docker/WSL smoke; hardened runner Linux dedicated (not workstation). State artifact format versioned; supported public contracts v1 freeze at GA.

## 11. Project-specific safety and failure matrix

| Threat / failure | Mandatory handling |
|---|---|
| Malicious PR manifest host mounts/docker.sock/privileged | safe typed launch manifest rejects; no real cluster creds |
| Image tags change between stages | pin digest, changing fingerprint invalidates results |
| Migration executes external side effect | network default deny, explicit approved typed recipe, guest-only DB |
| Read/write from old worker missed by load balancer | version-directed workload and per-version coverage required |
| Nontransactional DDL interrupted | checkpoint/explicit partial state; no auto blind retry |
| Missing historic event schema | unknown contract, record coverage gap |
| False PASS from health failure or empty workload | baseline warmup and required assertions/action counts, infra error not pass |
| Solver misses state due pruning | enumerate bounds and prune justification; empirical coverage separate |
| Rollback loses acknowledged writes | fail invariant; recovery observation exact ledger diff |
| Multi-tenant worker collision | project network/storage namespace, secret scope, no cross-project reads |
| User sends live kubeconfig | reject prod config; explicit lab context allowed/validated; no write to real cluster |
| Mutable feature flags or time drift | record snapshot and schedule; mismatch stale/unknown |
| API/LLM generates arbitrary shell plan | invalid schema/capability deny before execution |
| Artifact replay unsafe | validate digest/path/signature, isolated approved replay, no execution of bundled commands |

## 12. Tests and benchmark design

Layers: Rust property state transition, hash/order, guard constraints, bounded pruning; solver equivalence on finite tiny enumerated graphs; Go auth/migration/state/outbox tests; JSON schema contracts; Python model mocks/prompt injection; TypeScript UI tests; actual multi-version fixtures on Compose+kind, scenario-specific positive and negative controls. Cross-platform smoke pinned dependencies; load test with reference configs; fault drills and operator restore. No destructive tests against production. Every acceptance in trace SD-02.

| ID | Test and exact expected result |
|---|---|
| RL-T-01 | cross-project operations incl MCP/artifact blocked, no leakage (FR01/30) |
| RL-T-02 | digest mutation after spec creation rejects replay (FR02/27) |
| RL-T-03 | unknown migration or dependency marked insufficient, not silently valid (FR03/04/10) |
| RL-T-04 | AI invented invariant without approval denied (FR05/32) |
| RL-T-05 | historical null fixture triggers intended migration mismatch (FR06/14) |
| RL-T-06 | state canonicalization same input deterministic across run (FR07) |
| RL-T-07 | exhaustive small graph vs bounded planner; no missed path when bounds exhaustive (FR08/09) |
| RL-T-08 | reachable unsafe intermediate states despite final valid states (FR07/09) |
| RL-T-09 | timeout/pruning explicit unknown, no tested pass before run (FR09/25) |
| RL-T-10 | malicious guest manifest/network rejected before launch (FR11) |
| RL-T-11 | actual old/new replicas receive assigned workload; old column removed failure verified (FR12/20) |
| RL-T-12 | expand → dual-write compatible binary → backfill → switch → contract tested with guards (FR13/14/26) |
| RL-T-13 | interrupted partial DDL/backfill cannot falsely resume, rechecked checkpoint (FR13/19) |
| RL-T-14 | API old/new combinations, intentional 4xx distinguished from bug (FR15) |
| RL-T-15 | Avro/JSON event old/new consumers incl old pending event and duplicate messages (FR16) |
| RL-T-16 | cache old shape/flag toggles tested, invalidation phase recorded (FR17) |
| RL-T-17 | workload bounded deterministic and actual acknowledged writes not lost (FR18/20) |
| RL-T-18 | fault scenario only lab component, no external side effect (FR19) |
| RL-T-19 | baseline failed health => infra error, no green (FR21/25) |
| RL-T-20 | application rollback on incompatible new DB rejected (FR22/23) |
| RL-T-21 | restore loses accepted writes; verdict reports loss, not lossless (FR22/23) |
| RL-T-22 | failing sequence reduction retains same violation; best-found if budget (FR24) |
| RL-T-23 | candidates A/B rejected, valid supplied alternate selected with proof scope (FR25/26) |
| RL-T-24 | bundle tampering denied, fresh replay with no LLM works on compatible host (FR27) |
| RL-T-25 | duplicate signed webhook idempotent; unknown gate not pass (FR28/29) |
| RL-T-26 | CLI/API/SDK/MCP typed scope consistent; no production endpoint (FR29/30) |
| RL-T-27 | keyboard Builder→matrix→evidence/export; hypothesized vs observed clear (FR31) |
| RL-T-28 | local deterministic fallback, malicious prompts and plugin activation denied; plugin contract suite (FR32/33) |
| RL-T-29 | node loss, reaper, restore, cross-project isolation and quotas (FR34/35) |
| RL-T-30 | independent Compose/Helm setup, pinned release, signed outputs and docs (FR36) |

### RolloutBench

At least 60 curated release campaigns: >=30 known unsafe transitions, >=20 eligible feasible alternative paths, >=10 blocked/unknown/infra or clean controls (disjoint primary labels, some positive and failure subcases within campaigns); locked holdout >=18 stratified, use fixed seed/revision/workload, no training/tuning against locked set. Include old data/nulls, destructive schema, renamed API, mixed worker queues, backlog, restart/fault, write lost on rollback, healthy expand-contract, unsupported dynamic edge. Every certified runtime/store/broker has positive+negative. Publish results artifacts, versions, hardware, cold/cache setup and AI budgets. Compare static linter/constraint-only analysis and fixed manually provided release sequence at same evidence scope; model on/off at same budget. Metrics: unsafe actual/hypothetical outcomes separate, false tested-pass zero on negative suite; eligible alternative paths found and validated ≥70% of predetermined feasible holdout; verified replay rate ≥95%; measured time/cost, checked states/total modeled with truncation; no claim proof of unmodeled paths. No removal failed case from denominator unless new benchmark version documented. Human pilot time reduction target 30% exploratory not hard gate. Confirm NFR performance at small/medium reference host/declared cluster; no speculative throughput slogans.

## 13. Operations and integrator onboarding

Install local Docker Compose with dedicated lab network, metadata volume, model disabled by default, sandbox worker and test images. Quickstart fictional warehouse project old/new and migration scripts; `doctor` checks runtime, resources, pinned digests and permission. User creates release spec and test-only source snapshot, approves lab roles and test migrations; graph review -> plan -> rehearsal -> evidence; exports plan to CI with no production deploy permissions. Team profile OIDC, PG/CAS, worker pools, TLS, encrypted secrets and redaction, quota and deny-by-default. Kubernetes Helm control plane and separate lab nodes; operator lab namespace scoped, no cluster admin. Alert if candidate run budget, health, queue lag, model calls, lease/reaper, artifact corruption. Restore backup in clean environment and rerun fixture; upgrade metadata and plan schema with version compatibility, signed migrations; documented rollback/rebuild. Release profile supported version matrix and EOL, dependency patch policy. UI and logs show baseline vs candidate, no label safe without explicit evidence. See §17 for universal storage/security.

## 14. Risks, decisions and authoritative references

| Risk | Mitigation / decision owner |
|---|---|
| RolloutProof/Cutover overlap and faster rivals | Differentiation measured actual mixed-path synthesis/recovery, stage 0 validation and benchmark |
| State explosion | constraints, proven independence, capped search; UNKNOWN not proof |
| Static analysis misses dynamic query | approve contract/test, no inferred safety |
| Missing backward-compatible code candidate | CODE_CHANGE_REQUIRED, not auto generated safe plan |
| Environment fidelity | exact versions, certified profiles, workload coverage, unsupported declared |
| Data loss during recovery | acknowledged ledger, negative tests, roll-forward vs restore distinction |
| Nondeterminism/faults | bounded schedule and independent fresh runs, qualified results |
| Operational complexity for solo dev | Go modular monolith, isolated Rust engine, Compose first, cluster after safety and tests |
| Paid/cloud/private repo access | local default, explicit consent and resource budget; no real customer datasets |
| License/tool naming conflicts | check trademark/license, choose working name, Apache-2.0 proposed |
 
Implementation authority (pin exact versions at stage 0; claims must be tested, docs not proof): https://kubernetes.io/docs/concepts/workloads/controllers/deployment/ , https://argo-rollouts.readthedocs.io/en/latest/best-practices/ , https://www.postgresql.org/docs/ , https://dev.mysql.com/doc/ , https://docs.temporal.io/develop/go , https://microsoft.github.io/z3guide/ , https://opentelemetry.io/docs/ , https://modelcontextprotocol.io/ . Other prior art §1. Product name/licensing/publication approve once. D0/D1 decisions follow §16; D2 external creds/cost, real data, unsafe environment or lowering thresholds owner-only approval. Early default: synthetic PG/FastAPI sample, Compose, provider off, max 2 labs; stage 0 validate compatibility and threat model. 

## 15. Roadmap 0 → complete first GA

Every phase is a separate feature spec/plan/tasks per SDD, actual code/tests, demo and exit gate. No phase closes because folders exist. Each phase lists dependency, implementation deliverables, requirements and gate. Team parallel work possible only independent validated contracts.

| Stage | Dependencies | Deliverables | Mandatory exit gate |
|---|---|---|---|
| 0 Product, architecture and spikes | none | interviews/prior art, constitution, version locks, RolloutBench design, old+new tiny schema fixture, graph+SMT/Temporal/launcher/cancel spike, threat ADR | known mixed version failure observed; legal lab rights, scope and proof semantics approved (FR02/07/11/25) |
| 1 Repo & CI | 0 | Go modules/Rust crates/Python/TS, lockfiles, justfile, schemas, spec guard, CI, licenses/doc layout | clean clone build/lint/test, invalid schema rejected; SD gates |
| 2 Domain and policy | 1 | metadata migrations, RBAC/OIDC-local bootstrap, immutable spec/job states/outbox/CAS/approvals | role IDOR denied, retries idempotent (FR01/02, T01/02) |
| 3 Inventory & change classifier | 2 | local Git/source adapters, Compose/K8s parser, DDL/API/events/flag diff, provenance graph | unknown deps explained, fixture inventory matches (FR03/04/10, T03) |
| 4 Versioned contracts & fixture | 3 | typed invariant registry, old/new fixture generator, contract validation | no AI guessed rule pass, edge legacy rows preserved (FR05/06, T04/05) |
| 5 Rust IR | 3/4 | canonical state/effect semantics, transition reducer, graph, resource bounds | property/exhaustive small model tests (FR07, T06) |
| 6 Candidate compiler and solver | 5 | planner, guards, topological/SMT search/prune proof, counterexample reporting | enumerate known unsafe and alternate feasible paths, timeout unknown (FR08/09/26, T07–09) |
| 7 Isolation launcher | 2/4 | trusted launch spec, OCI pins, Compose, test network, scoped artifacts and reaper | hostile manifest/egress blocked, clean state isolated (FR11, T10) |
| 8 Mixed API and DB runtime | 7 | old/new replica routing, PG schema migration, ack ledger, workload compiler | real mixed old query failure and valid control (FR12/13/18/20, T11/17) |
| 9 Backfills & additional DB | 8 | phased expand/backfill/contract, idempotence/checkpoint, MySQL and migration command profile | partial DDL detected, verified backfill data invariants (FR13/14, T12/13) |
| 10 API/event/cache matrix | 8/9 | OpenAPI/gRPC adapter, Kafka/RabbitMQ, JSON/Avro, Redis and flags | old/new producer consumer pending payloads + cache tests (FR15–17, T14–16) |
| 11 Fault and workload lab | 8/10 | typed schedules, approved fault injection, latency/readiness/negative controls | ack ledger and isolation, unhealthy baseline classified (FR18–21, T17–19) |
| 12 Recovery experiments | 9–11 | rollback/forward/restore from checkpoints, irreversible boundary logic | old DB mismatch/ack loss not passed (FR22/23, T20/21) |
| 13 Workflow + evidence | 6/11/12 | Temporal campaign, deterministic gates, shrinker, CAS, replay bundle | real alternative path selected + replay; no false model-only pass (FR24–27, T22–24) |
| 14 AI suggestions / extension | 3/4/6/13 | provider contracts, policy, source-grounded suggestions, adapter conformance | no provider replay/AI authority, malicious plugin denied (FR32/33, T28) |
| 15 Public API/CLI/SDK/MCP | 13/14 | typed operations, CLI gate, resource scopes and MCP fallback, clients | contract and auth consistency (FR29/30, T26) |
| 16 UI & Git integrations | 15 | Builder, matrix, timeline, recovery visual evidence, signed CI/webhooks, accessibility | docs and independent install review, CI unknown blocked (FR28/31, T25/27) |
| 17 Hardened team/cluster | 7/13/15 | Kubernetes operator/run profile/Helm, OIDC, quotas, observability, backup/RPO/RTO, reaper | dedicated lab and hostile security/restore drills (FR34/35, T29) |
| 18 Full benchmark and certification | 0–17 | ≥60 campaigns, blind holds, verified real alternatives, p95 budgets, all supported profile test and independent pilots | RL-FR/RL-NFR/RL-T gates actual results, no P0/P1, docs updated |
| 19 RC, GA and support | 18 | freeze public v1, signed packages/images/SDK, upgrade docs, clean install+replay, English README/demo, release acceptance §18 | all gates including SD and complete final scope accepted (FR36, T30) |

Traceability: each stage includes exact FR/T groups; all missing or cross-stage NFR assigned on stage 1 baseline, 5/6 algorithm, 7/11 worker, 13 replay, 15/16 surfaces, 17 operations and 18 benchmark; final 100% coverage of IDs and signed evidence required. Estimated 32–52 full-time person-weeks solo depending on adapters/real fixtures, reestimate after stages 0, 6, 13 and 17. Not a promise; security/benchmark not cut to save time. Need 8 vCPU/32 GB for local mixed-profile reference and separate Linux lab cluster for GA. No live external account until authorized.

---

## 16. Engineering standards, Spec-Driven Development и управление изменениями

### 16.1. Source of truth

Этот документ — Master Product Specification для полного GA. Утверждается владельцем на этапе 0, переносится в `docs/specifications/technical-specification.md` с git revision и checksum. Название и номер редакции документа не являются версией приложения. Все FR/NFR, тестовые группы и этапы, перечисленные как обязательные, относятся к первому стабильному релизу. Alpha, beta и internal RC — промежуточные вехи, а не основания закрыть ТЗ. Новую необязательную функциональность добавлять через RFC только при доказанной ценности; не переносить обязательные требования в backlog без явного изменения Master.

SDD обязателен от первого коммита до GA и для поддержки. Основной dev workflow — GitHub Spec Kit (pin совместимую версию на этапе 0; не runtime dependency). При несовместимости клиента допустимы локальные templates/scripts, сохраняющие тот же процесс. Официальный ориентир: https://github.github.io/spec-kit/quickstart.html и https://github.com/github/spec-kit. Выбирается living-spec модель: спецификация не архивируется после coding, а развивается в git вместе с контрактами.

### 16.2. Project constitution

- Источник ожидаемого поведения — утверждённые contracts и invariants, не текст LLM и не случайно сложившийся код. Неизвестное отмечать UNKNOWN / BLOCKED.
- AI предлагает структурированные решения с provenance; deterministic executor, solver или человек по политике определяет допустимость. Никакого обхода approvals.
- Contract-first: REST/CLI/MCP, схемы, события, plugins, migration compatibility. Генерация SDK из versioned API, не ручное дублирование.
- Test-first для алгоритмов, проверок безопасности, state machines, data integrity и bugfix: Red → Green → Refactor. Для throwaway spikes допустимо исключение с пометкой, не переносить spike в production без review.
- Reproducibility: immutable source, input/seed/version/digest, test environment profile, offline replay where certified. Измеренные результаты отдельно от прогнозов.
- Privacy and security: наименьшие права; secrets не в prompts, telemetry, artifact, source или test fixture. Изоляция проекта, контроль egress, side effects и quotas по умолчанию.
- Не добавлять инфраструктуру ради списка технологий. ADR только при измеренной необходимости, фиксировать ограничения и trade-off.
- Open source: воспроизводимая установка, понятные контракты, sample data с лицензией, документация, отсутствие зависимости от чужого собственного pet project.
- Без fabricated approvals, подгонки thresholds, скрытых изменений scope, молчаливого игнорирования ошибок или выдачи гипотезы за подтверждённый факт.
- Maintainer отвечает за критерии accepted; инструменты CI и агенты не имитируют независимое human approval.

### 16.3. Lifecycle feature

| Шаг | Artifact | Gate |
|---|---|---|
| Constitution | project principles, Master revision | Утверждены scope/границы |
| Specify | `spec.md`, requirement IDs, user scenarios, non-goals | Каждое правило проверяемо, include error/deny/edge cases |
| Clarify | `decisions.md` | Разрешить блокирующие вопросы; default обратимых решений указан |
| Plan | `plan.md`, state model, API/contracts, ADR, threat model | Проектные интерфейсы/версии и отказоустойчивость согласованы |
| Checklist | review checklists | Согласованность, приватность, полнота, измеримость |
| Tasks | `tasks.md`, deps and test IDs | Каждый task имеет результат и проверку, порядок выполнения |
| Analyze | independent consistency check | Нет orphan IDs, конфликтов, неразрешённых критических допущений |
| Implement | tests, source, docs | Red/Green/Refactor; не менять требования задним числом |
| Converge | acceptance evidence, review report | Все gaps превращаются в задачи, а не удаляются из spec |
| Merge | protected PR, CI, trace links | Успешные tests/security checks, approved changes, актуальная документация |

Для каждой крупной части сделать feature folder `specs/NNN-short-name/` со spec/plan/tasks, contracts, checklists, decisions, test-plan, acceptance. В `docs/specifications/requirements.yaml` — stable IDs и source sections; `traceability.yaml` — ID→feature→task→test→PR→release evidence. Runtime evidence хранится в защищённом CAS/CI с checksums и expiry, в git только безопасные ссылки. Статусы planned, specified, ready, implemented, verified, accepted, blocked; состояние accepted требует фактического результата и подтверждения. Изменение spec делает зависимое evidence stale до rerun.

### 16.4. SDD / CI

- `.specify/memory/constitution.md`, `AGENTS.md` (инструкции агентам), `docs/adr/`, `docs/rfcs/`, `specs/`, `scripts/spec/`; `just spec-check`, `just spec-trace`, `just spec-contract-check`, `just spec-release-check`.
- Gate SD-01: Master revision и Constitution до production implementation; draft не считается approved.
- SD-02: 100% обязательных requirement IDs имеют feature и acceptance test/review criterion; no duplicates, no orphan IDs.
- SD-03: готовность feature до coding — spec/clarify/plan/checklist/tasks/analyze; исключение только явно маркированный research spike.
- SD-04: изменения public contracts соответствуют schemas; compatibility and regeneration tests.
- SD-05: failing/regression tests до исправления; проверены positive, negative, missing info, denial.
- SD-06: PR template содержит IDs/spec link/tasks/tests, security impact, contract diff, measured evidence; main protected.
- SD-07: CI check detects missing artifacts, invalid schema, unmapped requirement, stale evidence, unapproved changes; semantic review обязателен дополнительно.
- SD-08: независимый acceptance и review; no skipped failing tests for mandatory scope.
- SD-09: final traceability 100% accepted с фактическими artifacts; no unresolved critical/major gaps.
- SD-10: bug fixes связывать с исходным spec; change behavior requires RFC and test changes before implementation.
- SD-11: AI agent работает в разрешённом scope; не отправляет secret, не создаёт remote PR/release без полномочий.
- SD-12: аудит revision + approvals, возможность повторить CI по pinned checkout и tooling.

Разрешение решений: D0 локальные обратимые детали решает developer; D1 техническая архитектура — spike, benchmark, ADR и review; D2 право доступа, покупка/публикация, лицензия, облачная отправка конфиденциального материала, изменения безопасности, изменение обязательных scope/threshold — отдельное согласование владельца; D3 доказанный blocker — documented evidence и варианты. Независимые готовые задачи продолжаются. Не обещать полное отсутствие вопросов: реальные права, внешние аккаунты, vendor behavior и performance неизвестны до проверки. Не подменять их assumptions.

## 17. Общие эксплуатационные контракты, управление доступом и сопровождение

### 17.1. API и jobs

Все REST endpoints versioned (/v1), JSON schema + OpenAPI и problem+json errors. Общие fields: `request_id`, stable `code` (INVALID_INPUT, POLICY_DENIED, APPROVAL_REQUIRED, CONFLICT, RESOURCE_LIMIT, UNSUPPORTED, INCONCLUSIVE, INTERNAL_ERROR), human message, field errors, correlation ref. Human message не используется как verdict. List pagination cursor opaque, sort deterministic, filter by project. 404 по неизвестному/неразрешённому object as policy; authZ проверяется на каждой сущности/download/SSE. POST создания jobs принимает idempotency key (scope + hash input), одинаковый запрос возвращает logical job, иной body с тем же key — 409. Job state durable and separate from verdict; cancellation и approval idempotent. SSE event id, reconnect cursor, ordered per job; events не доверяют raw payload. Large artifacts stored CAS, metadata DB stores reference, size, hash, classification, ACL. No direct browser object-store credentials. CLI machine-readable output, documented exit codes: 0 operation completed as expected (не значит universal safety), 2 policy/validation/block, 3 known failed condition / unsafe, 4 incomplete/inconclusive/unsupported, 5 infra error; cancellation separate documented signal/128+ convention. All configurable hard limits server-enforced.

### 17.2. MCP, SDK, plugins

MCP server uses official SDK, stdio local first, Streamable HTTP authenticated via tested supported flow; apply server-side project scopes to tools/resources, typed structured outputs, pagination/size cap, jobs return handle, tool errors explicit. No payment, production writes, deployments, account connection or secret exposure by model. Approval belongs to external authenticated reviewer, not a free-text agent instruction. Resource IDs opaque, no arbitrary path/URL. Tool descriptors explain read-only vs effectful lab job; enforce policy independent of hints. Optional embedded MCP Apps only read-only evidence views with text fallback; MCP base client compatibility tested. Python/TS SDK generated or validated from OpenAPI with async job polling and idempotency, no admin token in browser. Document tested host integrations with config examples; no universal claim.

Plugins pinned digest/version, SPDX license, declared capabilities, typed input/output contracts, compatibility preflight, contract suite for normal/denied/timeout/cancel/retry/mismatch/cleanup. Trusted admin installs explicitly; no issue/message-triggered downloads or arbitrary code execution. Untrusted logic runs in sandbox with declared rights and resource quotas. Update cannot silently change execution policy, evidence or supported contract. Publish plugin guide and one third-party-style reference plugin.

### 17.3. Security, storage and operation

Threat model includes untrusted inputs (repo, payload, schema, prompt injection, malformed files, plugin, artifact), guest→host escapes, IDOR, cross-tenant access, credential leakage, replay/double side effect, confused deputy, supply-chain and denial of service. Threat matrix: asset, attacker assumptions, entry, mitigation, verification ID, residual risk. Treat LLM output as untrusted typed data; separate policy/authorization from AI. Parse with limits, sanitize paths, verify digests, reject symlink/traversal, zip bombs, and untrusted commands. Use read-only approved imports and synthetic fixtures; any real sample ingestion is separately approved, minimized, classified, redacted before provider egress, raw restricted buffer expires. No production mutation in supported GA workflow. Local personal mode defaults to loopback; team OIDC plus TLS and scoped service principals. Server-side project membership Owner/Admin/Reviewer/Developer/Operator/Service scoped; operator not automatic data reader. Signed webhook validation and replay protection; OAuth scopes minimal; unavailable external accounts block live certification (contract tests alone not claim live).
 
Execution profiles: trust-level and network policy explicit. Rootless Docker trusted local own material; team workers isolated dedicated Linux machines/sandbox or appropriate hardened runtime, no Docker socket, host mounts/namespaces, arbitrary privileged or direct control-plane creds in guests. Kubernetes namespace alone not security boundary. Build/download from allowed registry through reviewed route separate from experiment; offline with pinned cached inputs as supported. Job CPU, RAM, time, concurrency, model tokens, bytes and storage budgets; cancellation, retries only for idempotent logical operation. Leases and ownership persisted, cleanup and orphan reaper drills. Outbox for state and events, at-least-once delivery with dedup; no claim global exactly-once. 

Retention per project: defaults 30d sanitized evidence, 7d raw quarantined materials if allowed, audit metadata 90d, configurable retention respecting obligations. Delete/revoke applies filesystem/CAS refs, DB, derived artifacts, indexes, eventual backups by expiry. Legal hold with explicit authority and audit; no automatic irreversible wipe outside scope. OIDC/TLS, short-lived session/service credentials, encrypted storage according to deployment profile, rotate secrets, policy version; secrets in approved secret manager not environment dumps. Logs structured OTel trace and correlation ID, counters, durations, queue depth, cancellations, artifact bytes, cost/budgets and verdict rates; no raw sensitive payload or unbounded labels. Alert topics: backlog, lease expiry, data gap/coverage as appropriate, resource limits, provider failures, cleanup and backup. Operator runbook incident response, recovery, access revocation, secret rotate and restore check.

### 17.4. Reliability and deployment lifecycle

Local reference install via Compose without mandatory SaaS, `doctor` command checks versions, memory/disk, runtime, capabilities and permissions. Team profile with persistent PostgreSQL metadata and private S3-compatible CAS, separated API/worker roles; cluster profile where certified with Helm, network policy, secret references, dedicated sandbox worker nodes, scaling and pod disruptions, queues/load shed. PostgreSQL transactions protect metadata state; no distributed consistency assumed outside explicit contracts. CAS creates immutable content digest, reference lifecycle and retention GC with race-safe locks. Migration rehearsal with backups; forward-compatible metadata schema, tested older artifact/contract migrations, rollback or roll-forward plan. Graceful drain on update, no silent loss of outstanding approval/run state. Backup of metadata, configs and evidence according to project policy; optional PITR profile, documented reference RPO≤15 min / RTO≤2h targets verified via drill (not guarantee for arbitrary infra). 
CI: lint, type, unit/property, contract schemas, integration with pinned service images, E2E/negative and threat tests, deterministic replay, license/secret scan/dependency audit, SBOM, docs command smoke, release sign. Untrusted PR workflow never has publish secrets/privileged runner. Required CI checks; test isolation; controlled dedicated security runners. Release: Apache-2.0 proposed, owner approves before publication; SPDX notices, provenance/SBOM, signed OCI/container and downloadable artifacts, exact version compatibility + known limits, reproducible reference install from clean host, independent replay or verification without model. Bundle and container digests verified; don't execute arbitrary imported scripts; public README English, localizations and contributor guide; SECURITY.md, CODE_OF_CONDUCT, CONTRIBUTING, templates, changelog. Patch security fixes, backward-compatible minors, breaking majors with RFC/deprecation/migration; mandatory features not deferred to release after GA.

## 18. Финальная Definition of Done и проектная полнота

- [ ] Master / Constitution / final support matrix approved and all requirement IDs linked to accepted evidence; all original tests and SD gates pass.
- [ ] Все этапы roadmap завершены, no hidden mandatory TODO, no P0/P1. P0: unauthorized access/production change, leak, false safety/proof, corrupted evidence/data, privilege escalation. P1: mandatory supported workflow invalid, incorrect determinism, resource recovery failure, install/replay impossible on certified profile. P2 minor cosmetic/nonblocking documented with issue.
- [ ] Каждый claimed support profile has real positive and negative tests; unsupported modes honestly reported, live-provider compatibility separately marked; release docs exact versions and platform prerequisites.
- [ ] Actual measured benchmark + negative suites + security/ops drills and independent reproducibility demonstrate promised behavior; no fabricated accuracy, cost, stars or time saved.
- [ ] All user surfaces (CLI/API/SDK/MCP and web UI) available, consistent authorized behavior; works independently of other portfolio projects; example walkthrough in README runs from clean setup.
- [ ] Signed release artifacts/checksums, dependency licenses, synthetic/public sample permissions + no private user data, install/upgrade/rollback/migration docs, operator and contributor handbook, security policy are present.
- [ ] Human maintainer approves release and external publication; CI verifies trace; missing rights/hardware/benchmark evidence blocks affected certification.
- [ ] No automatic unapproved irreversible actions. Documented data limits, model limits and scope of proof vs empirical evidence. First 1.0 GA is final target; later patch/minor releases are maintenance or genuinely new optional scope.

Этот текст — полноценная конечная спецификация продукта, но не уже выполненная реализация и не попытка заранее предсказать неизвестные версии библиотек или реальные результаты benchmark. На каждом этапе SDD уточняет технический implementation plan, tests, file paths and exact pinned versions до coding. Если обнаружено противоречие, не переделывать цели молча: использовать предыдущие правила change control. Основные решения о технологии, scope, безусловных ограничениях, контрактах, acceptance и порядке разработки зафиксированы здесь.

## 19. Матрица трассировки обязательных требований (RTM)

Матрица фиксирует основной этап интеграции требования и обязательные тесты из §12; зависимые этапы из §15 также обязательны. Это план проверки, а не утверждение о выполненных тестах. На этапе 1 формируется машиночитаемая RTM (requirement → stage → implementation path → test ID → run artifact → acceptance status); gate RC сверяет её с этой таблицей. При дополнении покрытия новые test ID добавляются без удаления исходных требований. Все NFR должны иметь отдельный воспроизводимый test/benchmark artifact и фактическое измерение на этапе сертификации, а также профиль среды и актуальный статус.

| Requirement ID | Primary implementation stage | Required acceptance tests |
|---|---:|---|
| RL-FR-01 | 2 | RL-T-01 |
| RL-FR-02 | 2 | RL-T-02 |
| RL-FR-03 | 3 | RL-T-03 |
| RL-FR-04 | 3 | RL-T-03 |
| RL-FR-05 | 4 | RL-T-04 |
| RL-FR-06 | 4 | RL-T-05 |
| RL-FR-07 | 5 | RL-T-06, RL-T-08 |
| RL-FR-08 | 6 | RL-T-07 |
| RL-FR-09 | 6 | RL-T-07, RL-T-08, RL-T-09 |
| RL-FR-10 | 3 | RL-T-03 |
| RL-FR-11 | 7 | RL-T-10 |
| RL-FR-12 | 8 | RL-T-11 |
| RL-FR-13 | 9 | RL-T-12, RL-T-13 |
| RL-FR-14 | 9 | RL-T-12 |
| RL-FR-15 | 10 | RL-T-14 |
| RL-FR-16 | 10 | RL-T-15 |
| RL-FR-17 | 10 | RL-T-16 |
| RL-FR-18 | 11 | RL-T-17 |
| RL-FR-19 | 11 | RL-T-13, RL-T-18 |
| RL-FR-20 | 11 | RL-T-11, RL-T-17 |
| RL-FR-21 | 11 | RL-T-19 |
| RL-FR-22 | 12 | RL-T-20, RL-T-21 |
| RL-FR-23 | 12 | RL-T-20 |
| RL-FR-24 | 13 | RL-T-22 |
| RL-FR-25 | 13 | RL-T-09, RL-T-19, RL-T-23 |
| RL-FR-26 | 13 | RL-T-12, RL-T-23 |
| RL-FR-27 | 13 | RL-T-02, RL-T-24 |
| RL-FR-28 | 16 | RL-T-25 |
| RL-FR-29 | 15 | RL-T-25, RL-T-26 |
| RL-FR-30 | 15 | RL-T-01, RL-T-26 |
| RL-FR-31 | 16 | RL-T-27 |
| RL-FR-32 | 14 | RL-T-04, RL-T-28 |
| RL-FR-33 | 14 | RL-T-28 |
| RL-FR-34 | 17 | RL-T-29 |
| RL-FR-35 | 17 | RL-T-29 |
| RL-FR-36 | 19 | RL-T-30 |

Нефункциональные требования RL-NFR-01…20: отдельные stage-18 gates с ID каждого NFR, метрикой/ожидаемым результатом из §5 и тестовым artefact; release review stage-19 не допускает отсутствующих evidence.

Общие требования SD-01…SD-12 (§16) контролируются на каждом feature gate и итоговом RC. Все спецификации публичных протоколов также включаются в RTM (ссылка на контрактную схему и conformance suite).

