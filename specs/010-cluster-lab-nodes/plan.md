# Plan — 010 Dedicated lab nodes, node loss and retry

1. `internal/lab/labnodes.go`: toleration parsing, dedicated-node options from env, placement on
   every lab pod, dedicated-node checks, lost lab detection and exec watch; `internal/lab/kube.go`,
   `internal/lab/kuberuntime.go`, `internal/lab/kubemig.go` wired to it.
2. `internal/rehearsal/rehearsal.go`: a session whose trace did not pass checks the lab and records a
   loss as INFRA_ERROR.
3. `internal/cli/cli.go`: `rolloutlab retry`.
4. Helm: `deploy/helm/rolloutlab/values.yaml`, `templates/worker-lab.yaml`, `templates/_helpers.tpl`,
   anti-affinity in control-plane, operator and web templates; worker node and lease read rights.
5. Kind: `deploy/kind/kind-config.yaml` (control plane, lab node, general worker),
   `deploy/kind/values-lab-nodes.yaml`; `scripts/dev/kind-e2e.sh` placement, refusal, node-loss and
   restore drills.
6. Tests: unit tests on a fake API server, `TestKindDedicatedLabNodes` on kind; CI deploy-config
   renders the profile and its refusals; kind-e2e workflow.
7. Docs: deployment guide, threat model T15, traceability, specs/004 (PR #21); README and
   traceability with the recorded CI run (PR #31).

Failure model: no lab node, untainted lab node, pod on a shared node → UNSUPPORTED (INFRA_ERROR);
no Ready lab node → INCONCLUSIVE; exec into a lost pod → INCONCLUSIVE; lost lab in a session →
INFRA_ERROR; none is a pass.
