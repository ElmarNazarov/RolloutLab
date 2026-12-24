# Analyze

- IDs used: RL-FR-04, RL-FR-05, RL-FR-07, RL-FR-08, RL-FR-09, RL-FR-10, RL-FR-11, RL-FR-12, RL-FR-16, RL-FR-29,
  RL-NFR-16, RL-T-07, RL-T-11, RL-T-12; all exist in the requirement index (specs/revision-manifest.json) and traceability.yaml.
- Every test named in tasks.md exists with that exact name and is declared in traceability (RL-FR-04, RL-FR-08,
  RL-FR-10, RL-FR-12, RL-FR-16).
- RL-FR-16 stayed partial at the time of this analysis: Kafka was not in the lab, out-of-order delivery was not
  injected, non-default exchanges were not modelled. Superseded by specs/003-lab-events-cache: Kafka, exchanges
  and out-of-order delivery are in the lab and RL-FR-16 is implemented. The Go worker uses the default exchange only.
- RL-FR-12 stays implemented (its acceptance is met by the FastAPI rehearsal); the Go and NestJS rehearsals
  extend the support matrix and are recorded as passing in its notes.
- Conflict check: surface unknowns are coverage gaps, so a project whose framework is not recognised now gets
  an `api:` gap where it had none; this is intended (no route coverage was ever established).
- Worker variants (T-005-10 to T-005-14) add RL-FR-29 (init); RL-FR-12 and RL-FR-16 stay implemented, the new Docker
  rehearsals are recorded as passing. The Kafka rehearsal assumes the worker joins its group before
  the first window and that queueLag is observed every window (the workload publishes every window).
- Open assumptions: the reference images build with the pinned tags and lockfiles (TypeScript and Go sources
  compile with the same toolchains); the lab settles the worker's queue before checkpoints so acknowledged
  events are present (as in the RabbitMQ channel rehearsal). Both were confirmed by the Docker lab runs below.

## Lab results

All reference rehearsals pass in the Docker lab: TestDockerGoReferenceRehearsal, TestDockerNestJSReferenceRehearsal, TestDockerGoKafkaReferenceRehearsal and TestDockerNestJSWorkerRehearsal reach a tested best plan, and each PR-author order fails an invariant.
