# Plan

1. `internal/lab/proxy`: delay pipe (per-direction, per-chunk latency + jitter, ordered), state file
   parse/format, `Serve` per route; `cmd/labproxy` main (`serve`, `set`, `ready`).
2. `internal/lab`: `ContainerDecl.LatencyProxy` (+ schema), validation (declared port), proxy container spec
   (no caps, read-only, non-root, tmpfs /run), image build once (`ImageBuild`), insertion in `start`,
   removal with the replica, `SetLatency`, Partition/Heal of proxied targets.
3. `internal/releases` + workload schema: `latencyMs`, `jitterMs`, kind `stall`, `delay` requires `latencyMs`.
4. `internal/rehearsal`: mark delay targets in the run manifest, `delay` via `SetLatency`, `stall` via
   Freeze/Thaw, `workerInterrupt` mid-window with restart/reroute, recovery time and ack check; trace mode.
5. Image: build `rolloutlab-labproxy` in deploy/docker/Dockerfile, `ROLLOUTLAB_LABPROXY`.
6. Docs: ADR 0007, compatibility, CHANGELOG, traceability RL-FR-19, RL-T-18.

Failure model: proxy unavailable -> delay UNSUPPORTED with reason; heal failure -> INFRA (INCONCLUSIVE);
restart unhealthy -> observed failure; lost acked write -> FAIL via ackedPresent.
