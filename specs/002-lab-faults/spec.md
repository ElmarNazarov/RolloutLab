# 002 Lab faults (RL-FR-19, RL-FR-20, RL-FR-11, RL-T-18, RL-NFR-12)

## Scenarios

1. **Network latency (kind `delay`, mode `proxy-latency`).** For every target of a `delay` fault the lab
   puts a lab-owned TCP delay proxy in front of the target from the moment the target starts: the proxy
   holds the target's in-lab aliases on the declared port(s) and forwards to the target's unique
   container name; the target itself keeps no alias. Outside a fault window the proxy adds nothing.
   During the window (`atStep`, `durationMs`, default 3000 ms) every chunk forwarded in either
   direction is delayed by `latencyMs` plus a uniform random `[0, jitterMs]` (order preserved),
   for peers reaching the target by alias and for the workload driver's requests to that replica.
   The trace records `fault.injected` with action `delay`, mode `proxy-latency`, latency and jitter,
   and `fault.healed` when the latency is removed.
2. **Process stall (kind `stall`).** The former delay behaviour: the target container is paused
   (cgroup freezer) for `durationMs` and resumed; trace mode `pause`.
3. **Worker interruption (kind `workerInterrupt`).** At `atStep`, while the step's traffic window runs
   (after half of its requests completed), exactly one replica of the target service or worker is
   killed with SIGKILL. The trace records the loss (`fault.injected`, replicas before and after).
   With one replica the lab restarts it at once (no Docker restart policy) and records the recovery
   time; with several, the remaining replicas serve the rest of the window (reroute) and the lab
   restarts the killed replica after the window. Requests that failed after the kill are counted in
   `fault.recovered`. The checkpoint after the window evaluates the ack ledger (`ackedPresent`,
   RL-FR-20): acknowledged writes lost by the interruption fail the run.

## Deny and edge cases

- The proxy runs with no capabilities, read-only rootfs, non-root user (65534), no-new-privileges, only
  on the internal lab network, no host mounts, no published ports, no Docker socket; it has no
  control port: latency is set by a fixed-argv exec of the proxy binary (RL-FR-11, RL-T-18).
- Proxy image or binary unavailable, proxy not ready, target without a declared port, or target
  without a proxy: the delay is `UNSUPPORTED` with the reason, never reported as injected.
- A latency that cannot be removed at the end of the window is an infrastructure error (`INCONCLUSIVE`).
- `delay` without `latencyMs` is refused by the workload schema; `latencyMs` 1..60000, `jitterMs` 0..60000.
- `workerInterrupt` on a target with no running replica, on infrastructure or on an out-of-scope container: `UNSUPPORTED`.
- A kill the runtime refuses: `UNSUPPORTED`, never `fault.injected`.
- `workerInterrupt` without an `ackedPresent` invariant: acknowledged writes are not verified, `UNSUPPORTED`.
- A killed single replica that does not become healthy again is an observed failure of the revision.
- `timeout` on a proxied target partitions both target and proxy; healing restores the proxy's aliases.
- Declared faults a complete run never injected stay `UNSUPPORTED` (never pass).

## Non-goals

- tc/netem packet shaping (needs NET_ADMIN on guests, ADR 0007); UDP latency; packet loss or bandwidth limits.
- Latency on undeclared ports of a proxied target (reachable only by container name while proxied).
- Fault injection in Kubernetes labs (RL-FR-35). Delay and stall on the kube lab were added later by
  feature 004-cluster-lab (PR #6, PR #14): delay through a proxy pod, stall as mode `proxy-stall` of that proxy.
