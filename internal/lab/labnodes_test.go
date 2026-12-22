package lab

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// labNode is a node with the given labels, taints and readiness.
func labNode(name string, lbl map[string]string, taints []corev1.Taint, ready bool) *corev1.Node {
	st := corev1.ConditionTrue
	if !ready {
		st = corev1.ConditionUnknown
	}
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: lbl},
		Spec:   corev1.NodeSpec{Taints: taints},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: st}}}}
}

var (
	labSel   = map[string]string{"rolloutlab.io/lab": "true"}
	labTaint = []corev1.Taint{{Key: "rolloutlab.io/lab", Value: "true", Effect: corev1.TaintEffectNoSchedule}}
	labTol   = []KubeToleration{{Key: "rolloutlab.io/lab", Operator: "Equal", Value: "true", Effect: "NoSchedule"}}
)

// dedicatedFake is kubeFake with the dedicated-node profile and the given nodes; pods are bound to
// node bind (the scheduler's choice).
func dedicatedFake(t *testing.T, bind string, nodes ...*corev1.Node) (*KubeRuntime, *fake.Clientset) {
	t.Helper()
	k, cs, _ := kubeFake(t, func(p *corev1.Pod) { p.Spec.NodeName = bind })
	for _, n := range nodes {
		if _, err := cs.CoreV1().Nodes().Create(context.Background(), n, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	k.Opts.NodeSelector, k.Opts.Tolerations, k.Opts.RequireDedicatedNodes = labSel, labTol, true
	return k, cs
}

// RL-FR-35: tolerations parse as key=value:Effect (Equal) and key:Effect (Exists); a toleration
// without a key (it would tolerate every taint) and unknown effects are refused.
func TestParseTolerations(t *testing.T) {
	got, err := ParseTolerations("rolloutlab.io/lab=true:NoSchedule, sandbox:NoExecute")
	if err != nil {
		t.Fatal(err)
	}
	want := []KubeToleration{{Key: "rolloutlab.io/lab", Operator: "Equal", Value: "true", Effect: "NoSchedule"}, {Key: "sandbox", Operator: "Exists", Effect: "NoExecute"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v", got)
	}
	for _, bad := range []string{":NoSchedule", "=x:NoSchedule", "a=b", "a=b:Sometimes", "a=b c:NoSchedule"} {
		if _, err := ParseTolerations(bad); domain.CodeOf(err) != domain.CodeInvalidInput {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
	if got, err := ParseTolerations(""); err != nil || got != nil {
		t.Fatalf("empty: %v %v", got, err)
	}
}

// RL-FR-35: the worker reads the dedicated-node profile from its environment (Helm), and refuses
// to require dedicated nodes without a selector and tolerations.
func TestKubeOptionsDedicatedNodesFromEnv(t *testing.T) {
	env := map[string]string{"ROLLOUTLAB_KUBE_WORKER_NAMESPACE": "rolloutlab", "ROLLOUTLAB_KUBE_NODE_SELECTOR": "rolloutlab.io/lab=true",
		"ROLLOUTLAB_KUBE_NODE_TOLERATIONS": "rolloutlab.io/lab=true:NoSchedule", "ROLLOUTLAB_KUBE_REQUIRE_DEDICATED_NODES": "true"}
	o, err := KubeOptionsFromEnv(func(k string) string { return env[k] })
	if err != nil || !o.RequireDedicatedNodes || len(o.Tolerations) != 1 || o.NodeSelector["rolloutlab.io/lab"] != "true" {
		t.Fatalf("%+v %v", o, err)
	}
	env["ROLLOUTLAB_KUBE_NODE_TOLERATIONS"] = ""
	if _, err := KubeOptionsFromEnv(func(k string) string { return env[k] }); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("dedicated nodes without tolerations accepted: %v", err)
	}
	env["ROLLOUTLAB_KUBE_REQUIRE_DEDICATED_NODES"] = "maybe"
	if _, err := KubeOptionsFromEnv(func(k string) string { return env[k] }); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("bad flag accepted: %v", err)
	}
}

// RL-FR-35, RL-NFR-12: every pod the kube runner creates (lab pods, delay proxy pods, migration
// runner pods) carries the lab node selector, the lab tolerations and short lost-node tolerations.
func TestKubeLabPodsCarryPlacement(t *testing.T) {
	o := KubeOptions{NodeSelector: labSel, Tolerations: labTol, ProxyImage: "sha256:" + strings.Repeat("a", 64)}
	m := warehouseManifest(t)
	objs, err := KubeObjectsWith(m, map[string]int{"api-old": 1, "api-new": 1}, o)
	if err != nil {
		t.Fatal(err)
	}
	pods := []obj{}
	for _, x := range objs {
		if x["kind"] == "Pod" {
			pods = append(pods, x)
		}
	}
	pods = append(pods, kubeProxyPod(m, m.Containers[0], "api-old-0", "10.0.0.1", "", o))
	pods = append(pods, kubeRunnerPod(m, ToolJob{Image: "sha256:" + strings.Repeat("b", 64)}, "mig-1", o))
	if len(pods) < 4 {
		t.Fatalf("only %d pods", len(pods))
	}
	for _, p := range pods {
		spec := p["spec"].(obj)
		name := p["metadata"].(obj)["name"]
		if sel, _ := spec["nodeSelector"].(obj); sel["rolloutlab.io/lab"] != "true" {
			t.Errorf("%v: node selector %v", name, spec["nodeSelector"])
		}
		tol, _ := spec["tolerations"].([]obj)
		var lab, lost int
		for _, x := range tol {
			switch {
			case x["key"] == "rolloutlab.io/lab" && x["value"] == "true" && x["effect"] == "NoSchedule" && x["operator"] == "Equal":
				lab++
			case x["effect"] == "NoExecute" && x["tolerationSeconds"] == lostNodeTolerationSeconds:
				lost++
			case x["key"] == nil || x["key"] == "":
				t.Errorf("%v: toleration without a key tolerates every taint: %v", name, x)
			}
		}
		if lab != 1 || lost != 2 {
			t.Errorf("%v: tolerations %v", name, tol)
		}
	}
}

// RL-FR-35, RL-NFR-12 (section 11: a namespace alone is not a security boundary): with dedicated
// sandbox nodes required, the runner refuses before creating anything when no node carries the lab
// labels, when a labelled node is not tainted for the lab only, or when no dedicated node is Ready;
// the refusal is never a pass. With a Ready dedicated node the lab comes up there.
func TestKubeRuntimeRequiresDedicatedNodes(t *testing.T) {
	ctx := context.Background()
	m := warehouseManifest(t)
	cases := []struct {
		name  string
		nodes []*corev1.Node
		code  domain.Code
		msg   string
	}{
		{"no lab node", []*corev1.Node{labNode("shared", nil, nil, true)}, domain.CodeUnsupported, "no node carries the lab node labels"},
		{"label without taint", []*corev1.Node{labNode("lab-1", labSel, labTaint, true), labNode("lab-2", labSel, nil, true)}, domain.CodeUnsupported, "lab-2 carry the lab node labels rolloutlab.io/lab=true but no NoSchedule/NoExecute taint"},
		{"other taint", []*corev1.Node{labNode("lab-1", labSel, []corev1.Taint{{Key: "gpu", Effect: corev1.TaintEffectNoSchedule}}, true)}, domain.CodeUnsupported, "no NoSchedule/NoExecute taint"},
		{"prefer only", []*corev1.Node{labNode("lab-1", labSel, []corev1.Taint{{Key: "rolloutlab.io/lab", Value: "true", Effect: corev1.TaintEffectPreferNoSchedule}}, true)}, domain.CodeUnsupported, "no NoSchedule/NoExecute taint"},
		{"lab node lost", []*corev1.Node{labNode("lab-1", labSel, labTaint, false)}, domain.CodeInconclusive, "no dedicated lab node"},
	}
	for _, c := range cases {
		k, cs := dedicatedFake(t, "lab-1", c.nodes...)
		_, err := k.Up(ctx, m)
		if domain.CodeOf(err) != c.code || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v", c.name, err)
		}
		if nss, _ := cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); len(nss.Items) != 0 {
			t.Errorf("%s: a refused lab created namespaces", c.name)
		}
	}
	k, cs := dedicatedFake(t, "")
	k.Opts.Tolerations = nil
	if _, err := k.Up(ctx, m); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("no tolerations: %v", err)
	}
	_ = cs

	k, cs = dedicatedFake(t, "lab-1", labNode("lab-1", labSel, labTaint, true), labNode("shared", nil, nil, true))
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	pods, _ := cs.CoreV1().Pods(l.Network).List(ctx, metav1.ListOptions{})
	for _, p := range pods.Items {
		if p.Spec.NodeSelector["rolloutlab.io/lab"] != "true" || p.Spec.NodeName != "lab-1" {
			t.Errorf("%s: %v on %s", p.Name, p.Spec.NodeSelector, p.Spec.NodeName)
		}
	}
	if len(pods.Items) == 0 {
		t.Fatal("no lab pod")
	}
}

// RL-FR-35, RL-NFR-12: a lab pod the scheduler put on a node that is not a dedicated lab node is
// refused and removed and the lab is torn down (the result is an infrastructure refusal).
func TestKubeRuntimeRefusesPodOnSharedNode(t *testing.T) {
	ctx := context.Background()
	k, cs := dedicatedFake(t, "shared", labNode("lab-1", labSel, labTaint, true), labNode("shared", nil, nil, true))
	m := warehouseManifest(t)
	_, err := k.Up(ctx, m)
	if domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "scheduled on node shared, which is not a dedicated lab node") {
		t.Fatalf("pod on a shared node: %v", err)
	}
	pods, _ := cs.CoreV1().Pods(KubeNamespace(m.LabID)).List(ctx, metav1.ListOptions{})
	if len(pods.Items) != 0 {
		t.Fatalf("pods left on the shared node: %d", len(pods.Items))
	}
	if _, err := cs.CoreV1().Namespaces().Get(ctx, KubeNamespace(m.LabID), metav1.GetOptions{}); err == nil {
		t.Fatal("lab namespace survived the refusal")
	}
	// Without the requirement the same placement is accepted (selector only, the existing profile).
	k, _ = dedicatedFake(t, "shared", labNode("lab-1", labSel, labTaint, true), labNode("shared", nil, nil, true))
	k.Opts.RequireDedicatedNodes = false
	if _, err := k.Up(ctx, m); err != nil {
		t.Fatal(err)
	}
}

// RL-T-29, RL-NFR-10: LabLost finds lab pods lost to the infrastructure: a deleted (evicted) pod, a
// pod that stopped running, a pod on a node that is not Ready, and (thorough) a pod on a node whose
// heartbeat lease is stale; a healthy lab with a fresh heartbeat reports nothing.
func TestKubeRuntimeLabLost(t *testing.T) {
	ctx := context.Background()
	old := nodeLostAfter
	nodeLostAfter = 200 * time.Millisecond
	t.Cleanup(func() { nodeLostAfter = old })
	up := func(t *testing.T) (*KubeRuntime, *fake.Clientset, *Lab) {
		k, cs := dedicatedFake(t, "lab-1", labNode("lab-1", labSel, labTaint, true))
		l, err := k.Up(ctx, warehouseManifest(t))
		if err != nil {
			t.Fatal(err)
		}
		return k, cs, l
	}
	renew := func(cs *fake.Clientset, at time.Time) {
		ls := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: "lab-1", Namespace: NodeLeaseNamespace},
			Spec: coordinationv1.LeaseSpec{RenewTime: &metav1.MicroTime{Time: at}}}
		if _, err := cs.CoordinationV1().Leases(NodeLeaseNamespace).Update(ctx, ls, metav1.UpdateOptions{}); err != nil {
			_, _ = cs.CoordinationV1().Leases(NodeLeaseNamespace).Create(ctx, ls, metav1.CreateOptions{})
		}
	}

	k, cs, l := up(t)
	renew(cs, time.Now().Add(time.Second))
	if err := k.LabLost(ctx, l, true); err != nil {
		t.Fatalf("healthy lab: %v", err)
	}

	db := l.ByRole("database")
	if err := cs.CoreV1().Pods(l.Network).Delete(ctx, db.ID, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := k.LabLost(ctx, l, false); domain.CodeOf(err) != domain.CodeInconclusive || !strings.Contains(err.Error(), db.ID+" (pod gone)") {
		t.Fatalf("evicted pod: %v", err)
	}

	k, cs, l = up(t)
	db = l.ByRole("database")
	p, _ := cs.CoreV1().Pods(l.Network).Get(ctx, db.ID, metav1.GetOptions{})
	p.Status.Phase, p.Status.Reason = corev1.PodFailed, "NodeLost"
	_, _ = cs.CoreV1().Pods(l.Network).UpdateStatus(ctx, p, metav1.UpdateOptions{})
	if err := k.LabLost(ctx, l, false); err == nil || !strings.Contains(err.Error(), "phase Failed, NodeLost") {
		t.Fatalf("failed pod: %v", err)
	}

	k, cs, l = up(t)
	n, _ := cs.CoreV1().Nodes().Get(ctx, "lab-1", metav1.GetOptions{})
	n.Status.Conditions[0].Status = corev1.ConditionUnknown
	_, _ = cs.CoreV1().Nodes().UpdateStatus(ctx, n, metav1.UpdateOptions{})
	if err := k.LabLost(ctx, l, false); err == nil || !strings.Contains(err.Error(), "node lab-1 not Ready") {
		t.Fatalf("node not ready: %v", err)
	}

	k, cs, l = up(t)
	renew(cs, time.Now().Add(-time.Minute))
	if err := k.LabLost(ctx, l, false); err != nil {
		t.Fatalf("a quick check must not wait for the heartbeat: %v", err)
	}
	if err := k.LabLost(ctx, l, true); err == nil || !strings.Contains(err.Error(), "heartbeat lost") {
		t.Fatalf("stale heartbeat: %v", err)
	}
	// Through a wrapper (the campaign's lab slots wrap the runtime).
	if err := LabLost(ctx, unwrapped{k}, l, true); err == nil {
		t.Fatal("LabLost through a wrapper found nothing")
	}
}

// hangingExec never answers until its context ends, like an exec to a pod on a stopped node.
type hangingExec struct{}

func (hangingExec) Exec(ctx context.Context, _, _, _ string, _ []string, _ []byte) (*ExecResult, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// RL-T-29: an exec into a pod whose node stopped reporting does not hang: it ends as an
// infrastructure error (INCONCLUSIVE) once the node is not Ready or the pod is gone.
func TestKubeExecEndsWhenNodeLost(t *testing.T) {
	ctx := context.Background()
	old := execWatchInterval
	execWatchInterval = 10 * time.Millisecond
	t.Cleanup(func() { execWatchInterval = old })
	k, cs := dedicatedFake(t, "lab-1", labNode("lab-1", labSel, labTaint, true))
	l, err := k.Up(ctx, warehouseManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	db := l.ByRole("database")
	k.Executor = hangingExec{}
	n, _ := cs.CoreV1().Nodes().Get(ctx, "lab-1", metav1.GetOptions{})
	n.Status.Conditions[0].Status = corev1.ConditionUnknown
	_, _ = cs.CoreV1().Nodes().UpdateStatus(ctx, n, metav1.UpdateOptions{})
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	_, err = k.Exec(tctx, l, db, []string{"true"}, nil)
	if domain.CodeOf(err) != domain.CodeInconclusive || !strings.Contains(err.Error(), "node lab-1 not Ready") || time.Since(start) > 3*time.Second {
		t.Fatalf("exec on a lost node: %v after %s", err, time.Since(start))
	}
	// A caller's own cancellation stays a cancellation.
	n.Status.Conditions[0].Status = corev1.ConditionTrue
	_, _ = cs.CoreV1().Nodes().UpdateStatus(ctx, n, metav1.UpdateOptions{})
	cctx, ccancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer ccancel()
	if _, err := k.Exec(cctx, l, db, []string{"true"}, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("caller deadline: %v", err)
	}
}

type unwrapped struct{ Runtime }

func (u unwrapped) Unwrap() Runtime { return u.Runtime }
