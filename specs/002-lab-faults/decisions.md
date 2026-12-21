# Decisions

- D1: latency is added by an in-lab TCP proxy, not tc/netem: netem needs NET_ADMIN in the guest's network
  namespace (forbidden for guests by RL-FR-11) or a privileged helper sharing it (ADR 0007).
- D2: the proxy is inserted when the target starts, not at the start of the window. Docker cannot move an
  alias without disconnecting the endpoint, which would break the target's open connections (a partition,
  not latency). Cost: one extra hop for the whole run, only for targets named by a `delay` fault.
- D3: latency is read per forwarded chunk, so it applies per direction to every connection opened during
  the window and also to connections already open (pooled database connections get slower too).
  Connections opened before the window carry no latency before it starts; data already in flight when
  the window ends may still be delayed once.
- D4: jitter is optional (default 0); a chunk's delay is `latencyMs + U[0, jitterMs]`, never earlier than the
  previous chunk of the same direction (no reordering inside a TCP stream).
- D5: the proxy image is built once per binary digest (`rolloutlab-labproxy:<sha256[:16]>`, FROM scratch,
  USER 65534) from the `rolloutlab-labproxy` binary shipped next to `rolloutlab`
  (`ROLLOUTLAB_LABPROXY` overrides the path); a cached image is reused.
- D6: a `delay` targets one replica (the first, like `stall` and `timeout`), all versions of a service are
  proxied because the first replica may be either version.
- D7: `workerInterrupt` fires after half of the window's requests completed, so traffic is in flight before
  and after the kill. One replica: restart at once, recovery time = kill to healthy. Several: kill exactly one
  (the first), others serve, restart after the window. Docker restart policies stay `no`.
- D8: the old pause behaviour stays available as kind `stall`; `delay` now requires `latencyMs`
  (breaking for workloads that used `delay` without it; they move to `stall`).
