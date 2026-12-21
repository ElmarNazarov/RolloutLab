# 0007 Unprivileged network delay proxy instead of tc/netem

Status: accepted (RL-FR-19, RL-FR-11, RL-T-18)

**Context.** A `delay` fault must add network latency to the traffic of one lab component during a
step's traffic window. The usual tool, `tc qdisc ... netem`, changes the queueing discipline of an
interface and needs `CAP_NET_ADMIN` in the network namespace of the target. Guest (application)
containers get no capabilities at all (RL-FR-11), and a privileged helper joined to a guest's
network namespace would hold that capability next to untrusted code and needs a tc-capable image.
A container pause (cgroup freezer) needs nothing, but it stalls every process of the target: it is
a different fault, not latency.

**Decision.** Latency is added by a lab-owned TCP delay proxy (`cmd/labproxy`, built from this
repository). For every container a `delay` fault targets, the lab starts the proxy when the
target starts: the proxy holds the target's in-lab aliases on the declared port(s) and forwards to
the target's unique container name; the target keeps no alias. The worker drives that replica
through the proxy too. The proxy runs with no capabilities, a read-only root filesystem, user
65534, no-new-privileges, only the internal lab network, no mounts but a tiny tmpfs, no published
ports and no Docker socket. It has no control port: the lab sets the latency by exec'ing the proxy
binary with a fixed argv (`set -latency-ms N -jitter-ms M`). Each forwarded chunk is delayed by
`latencyMs + U[0, jitterMs]` per direction, never earlier than the previous chunk (no reordering).
The image is `FROM scratch` with the proxy binary only, built once per binary digest without
network. The former pause stays available as kind `stall`.

**Consequences.** Delay faults need no capability anywhere. Latency is per forwarded chunk of TCP
connections, not per packet: no UDP, no packet loss or bandwidth shaping, undeclared ports of a
proxied target are reachable only by container name. A proxied target has one extra hop for the
whole run. Proxy image, binary or readiness missing: the delay is `UNSUPPORTED` with the reason; a
latency that cannot be removed is an infrastructure error (`INCONCLUSIVE`).

**Amendment (RL-FR-35).** The Kubernetes API cannot pause a pod, so the kube lab injects `stall`
through the same proxy: stall targets get a proxy pod and the lab switches it to mode `stall`
(`rolloutlab-labproxy mode stall`, fixed argv, acknowledged like the latency), which holds every
forwarded chunk of every connection in both directions until `mode forward` releases them in order.
Unlike a pause, the target's own processes and outbound traffic keep running; traces record mode
`proxy-stall`. The Docker lab keeps pausing.

**Alternatives.** `tc`/netem in the guest (needs `NET_ADMIN` on guests; rejected by RL-FR-11);
a privileged sidecar sharing the guest's network namespace (capability next to guest code, needs
a tc-capable image; rejected); moving the alias to a proxy only during the window (Docker cannot
move an alias without disconnecting the endpoint, which would cut open connections: a partition,
not latency); pausing the target (kept as `stall`).
