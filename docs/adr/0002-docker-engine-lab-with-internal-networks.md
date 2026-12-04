# 0002 Lab on the Docker Engine API with internal networks

Status: accepted (RL-FR-11, RL-FR-12, RL-NFR-12)

**Context.** Rehearsals need real old/new containers and a real database, without egress or host
exposure, on a developer workstation.

**Decision.** The launcher talks to the Docker Engine API directly. Each lab gets its own
`internal` bridge network (no gateway), containers without published ports, privileges, host
mounts or capabilities, and labels for lease-based reaping. The worker must run inside a container
so it can join the lab network; without that, campaigns degrade to `MODEL_ONLY` and say why.

**Consequences.** No dependency on Compose at run time; manifests are validated before launch.
The personal profile mounts the Docker socket, which is root-equivalent and documented as such.
Kubernetes labs are generated as manifests (restricted Pod Security, NetworkPolicy) but the
cluster runner is not certified yet.

**Alternatives.** Shelling out to `docker compose` (executes user-supplied files; rejected);
microVMs (stronger isolation, not portable to the reference workstation yet).
