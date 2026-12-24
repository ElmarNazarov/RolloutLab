# Plan

1. `internal/lab/kube.go`: object builders split into lab objects (namespace, default-deny and
   lab-network policies, quota, headless service, runner RoleBinding), `kubePod` and `kubeService`;
   `KubeOptions` (worker identity, image users, pull policy, node selector, runner role).
2. `internal/lab/lab.go`: `writablePaths` shared by Docker and kube; `ContainerDecl.ImageRef`.
3. `internal/lab/kuberuntime.go`: `KubeRuntime` (Up, StartReplica, StopReplica, Kill, Exec, Logs,
   Partition/Heal, SetLatency and Freeze/Thaw (proxy mode stall) through a delay proxy pod, Down, Reap/ReapOwned). `kubeexec.go`: pods/exec executor,
   in-cluster and kind kubeconfig constructors.
4. `internal/boot`: `ROLLOUTLAB_LAB_MODE=kube`, `Plane.Kube`, `LabReaper`; CLI reaper uses it.
5. Helm: `worker.labMode: kube`, `templates/worker-lab.yaml` (service account, roles, admission
   policy, worker egress), worker env.
6. `internal/lab/kind_test.go`, `scripts/dev/kind-e2e.sh`, `.github/workflows/kind-e2e.yml`; helm
   template of the kube profile in `ci.yml`.
7. Docs (deployment, compatibility, SECURITY) and traceability RL-FR-35.
8. `cmd/labproxy` mode stall/forward; `releases.Lock` volumes and `release pin` (`DockerRuntime.PinImage`);
   `ContainerDecl.ImageVolumes`; kind fault rehearsal overlay `deploy/kind/rehearsal-faults`.
9. Added by PR #21 (010-cluster-lab-nodes): `internal/lab/labnodes.go` (dedicated lab nodes, lost lab pods),
   `rolloutlab retry`, multi-node kind (`deploy/kind/kind-config.yaml`) with node-loss and restore drills.

Failure model: configuration error -> start-up error; pod start failure -> lab error (never pass);
infrastructure not ready -> INCONCLUSIVE; unsupported fault -> UNSUPPORTED; foreign or live
namespace -> CONFLICT.
