package lab

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// Migration tool runners in the Kubernetes lab (RL-FR-13, RL-FR-35). Like the Docker runner
// (migrunner.go) every job gets a pod of its own: the digest-pinned runner image as user 65534
// under restricted Pod Security, read-only root filesystem, no capabilities, no service account
// token, only memory emptyDirs writable, idle until the launcher unpacks the job files and execs
// the fixed steps. The pod never joins the lab network (no LabelNet): the namespace default-deny
// policy isolates it, and two policies of its own open exactly one path, runner to the lab
// database's port. Pod and policies are deleted after the job; Down deletes the namespace anyway.

var _ ToolRunner = (*KubeRuntime)(nil)

// kubeRunnerPodName is the pod of runner job n.
func kubeRunnerPodName(n int64) string { return fmt.Sprintf("migrate-%d", n) }

// runnerIDs is RunnerUser as pod user and group.
var runnerIDs = KubeIDs{UID: 65534, GID: 65534}

// kubeRunnerPod renders the runner pod of a job.
func kubeRunnerPod(m Manifest, job ToolJob, name string, o KubeOptions) obj {
	keys := make([]string, 0, len(job.Env))
	for k := range job.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	env := []obj{}
	for _, k := range keys {
		env = append(env, obj{"name": k, "value": job.Env[k]})
	}
	sc := obj{"allowPrivilegeEscalation": false, "capabilities": obj{"drop": []string{"ALL"}}, "seccompProfile": obj{"type": "RuntimeDefault"},
		"runAsNonRoot": true, "readOnlyRootFilesystem": true, "runAsUser": runnerIDs.UID, "runAsGroup": runnerIDs.GID}
	spec := obj{"automountServiceAccountToken": false, "enableServiceLinks": false, "restartPolicy": "Never",
		"securityContext": obj{"runAsNonRoot": true, "seccompProfile": obj{"type": "RuntimeDefault"}, "fsGroup": runnerIDs.GID},
		"containers": []obj{{"name": "main", "image": job.Image, "imagePullPolicy": o.pullPolicy(), "command": []string{"sleep"}, "args": []string{"900"},
			"env": env, "securityContext": sc, "resources": kubeResources(1024, 1),
			"volumeMounts": []obj{{"name": "tmp", "mountPath": "/tmp"}, {"name": "work", "mountPath": RunnerWorkDir}}}},
		"volumes": []obj{
			{"name": "tmp", "emptyDir": obj{"medium": "Memory", "sizeLimit": fmt.Sprintf("%dMi", DefaultTmpfsMB/4)}},
			{"name": "work", "emptyDir": obj{"medium": "Memory", "sizeLimit": fmt.Sprintf("%dMi", DefaultTmpfsMB)}},
		}}
	if len(o.NodeSelector) > 0 {
		sel := obj{}
		for k, v := range o.NodeSelector {
			sel[k] = v
		}
		spec["nodeSelector"] = sel
	}
	return obj{"apiVersion": "v1", "kind": "Pod",
		"metadata": obj{"name": name, "namespace": KubeNamespace(m.LabID), "annotations": obj{LabelLab: m.LabID},
			"labels": obj{LabelLab: kubeLabelValue(m.LabID), LabelRole: "migration", LabelPod: name}},
		"spec": spec}
}

// kubeRunnerPolicies are the two policies of a runner pod: its egress goes only to the lab
// database pod's port (no DNS: the runner addresses the database by pod IP) and nothing may reach
// it; the database admits the runner on that port. Every other path stays closed by the namespace
// default-deny policy.
func kubeRunnerPolicies(m Manifest, runner, dbPod string, port int) []obj {
	ns := KubeNamespace(m.LabID)
	lbl := obj{LabelLab: kubeLabelValue(m.LabID), LabelRole: "migration"}
	ports := []obj{{"protocol": "TCP", "port": port}}
	return []obj{
		{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": obj{"name": runner + "-egress", "namespace": ns, "labels": lbl},
			"spec": obj{"podSelector": obj{"matchLabels": obj{LabelPod: runner}}, "policyTypes": []string{"Ingress", "Egress"},
				"egress": []obj{{"to": []obj{{"podSelector": obj{"matchLabels": obj{LabelPod: dbPod}}}}, "ports": ports}}}},
		{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": obj{"name": runner + "-db", "namespace": ns, "labels": lbl},
			"spec": obj{"podSelector": obj{"matchLabels": obj{LabelPod: dbPod}}, "policyTypes": []string{"Ingress"},
				"ingress": []obj{{"from": []obj{{"podSelector": obj{"matchLabels": obj{LabelPod: runner}}}}, "ports": ports}}}},
	}
}

// RunTool runs a migration tool job against the lab database (RL-FR-13, RL-FR-35).
func (k *KubeRuntime) RunTool(ctx context.Context, l *Lab, job ToolJob) (*ToolResult, error) {
	if err := job.Validate(); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(l.Network, "rl-") {
		return nil, domain.E(domain.CodePolicyDenied, "refusing to run %s outside a lab namespace", job.Tool)
	}
	if k.Executor == nil {
		return nil, domain.E(domain.CodeInternal, "kube lab has no pod executor")
	}
	db := l.ByRole("database")
	if db == nil {
		return nil, domain.E(domain.CodeInvalidInput, "lab %s has no database", l.ID)
	}
	port := db.Port
	if port == 0 {
		port = 5432
		if db.Engine == EngineMySQL {
			port = 3306
		}
	}
	archive, err := tarFiles(job.Files)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "pack %s job files", job.Tool)
	}
	name := kubeRunnerPodName(runnerSeq.Add(1))
	cleanup := func(f func(context.Context)) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		f(cctx)
	}
	for _, p := range kubeRunnerPolicies(l.Manifest, name, db.ID, port) {
		pn := p["metadata"].(obj)["name"].(string)
		if _, err := k.create(ctx, p); err != nil {
			return nil, domain.Wrap(domain.CodeInternal, err, "create %s runner policy", job.Tool)
		}
		defer cleanup(func(c context.Context) {
			if err := k.Client.NetworkingV1().NetworkPolicies(l.Network).Delete(c, pn, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				l.addNote(fmt.Sprintf("runner policy %s not removed: %v", pn, err))
			}
		})
	}
	if _, err := k.create(ctx, kubeRunnerPod(l.Manifest, job, name, k.Opts)); err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "create %s runner", job.Tool)
	}
	defer cleanup(func(c context.Context) { k.deletePod(c, l.Network, name, 0) })
	if _, err := k.waitRunning(ctx, l, name); err != nil {
		return nil, domain.Wrap(domain.CodeOf(err), err, "start %s runner", job.Tool)
	}
	r, err := k.Executor.Exec(ctx, l.Network, name, "main", []string{"tar", "-x", "-f", "-", "-C", RunnerWorkDir}, archive)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "unpack %s job files", job.Tool)
	}
	if r.ExitCode != 0 {
		return nil, domain.E(domain.CodeInternal, "unpack %s job files: %s", job.Tool, tail(string(r.Stderr), 300))
	}
	res := &ToolResult{OK: true}
	for _, argv := range job.Steps {
		r, err := k.Executor.Exec(ctx, l.Network, name, "main", argv, nil)
		if err != nil {
			return res, domain.Wrap(domain.CodeInternal, err, "run %s", job.Tool)
		}
		res.Steps = append(res.Steps, ToolStep{Argv: redactArgv(argv), ExitCode: r.ExitCode,
			Output: strings.ReplaceAll(tail(string(r.Stdout)+string(r.Stderr), 2000), LabSecretValue, "***")})
		if r.ExitCode != 0 {
			res.OK = false
			break
		}
	}
	return res, nil
}
