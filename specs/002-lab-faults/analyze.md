# Analyze

- IDs used: RL-FR-19, RL-FR-20, RL-FR-11, RL-T-18, RL-NFR-12, SD-03, SD-05; all exist in the requirement index (specs/revision-manifest.json) and traceability.yaml.
- Every test named in tasks.md must exist with that exact name and be declared in traceability (RL-FR-19, RL-T-18).
- Conflict check: RL-FR-11 forbids capabilities on guests; the proxy is lab-owned and also gets none, so the
  rule holds for every container. `delay` changes meaning (latency instead of pause); pause stays as `stall`.
- Open assumptions: Docker embedded DNS resolves container names and aliases per connection (the proxy
  dials the target's container name on every accepted connection).
- Later changes: the Docker tests TestDockerDelayProxyLatency and TestDockerWorkerInterrupt run in the ci.yml
  lab tests step; the proxy gained mode stall/forward for the Kubernetes lab (004-cluster-lab, PR #14), the
  Docker lab keeps pausing for `stall`. tc/netem stays a non-goal (ADR 0007).
