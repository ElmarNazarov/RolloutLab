package lab

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8slabels "k8s.io/apimachinery/pkg/labels"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// Dedicated lab nodes (RL-FR-35, RL-NFR-12, technical specification section 11): a Kubernetes
// namespace alone is not a security boundary, so the cluster profile can require that lab pods run
// only on dedicated sandbox nodes. A dedicated node carries the lab node selector's labels and a
// NoSchedule or NoExecute taint the lab tolerates, which keeps every other workload (the control
// plane included) off it. With RequireDedicatedNodes the runner refuses to start a lab unless such
// nodes exist and every lab node is one, and refuses any lab pod the scheduler put elsewhere. The
// refusals are errors of the lab (UNSUPPORTED or INCONCLUSIVE), so a campaign records an
// infrastructure outcome and never a pass.

// KubeToleration is one toleration added to every lab pod (Helm worker.kube.labTolerations).
type KubeToleration struct {
	Key      string `json:"key"`
	Operator string `json:"operator"` // Equal (with Value) or Exists
	Value    string `json:"value,omitempty"`
	Effect   string `json:"effect"` // NoSchedule, PreferNoSchedule or NoExecute
}

var tolerationEffects = map[string]bool{"NoSchedule": true, "PreferNoSchedule": true, "NoExecute": true}

// ParseTolerations parses "key=value:Effect" (operator Equal) and "key:Effect" (operator Exists),
// comma-separated (ROLLOUTLAB_KUBE_NODE_TOLERATIONS). A key is required: a toleration without a
// key would tolerate every taint, so dedicated nodes of other purposes would accept lab pods.
func ParseTolerations(s string) ([]KubeToleration, error) {
	var out []KubeToleration
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kv, effect, ok := strings.Cut(part, ":")
		if !ok || !tolerationEffects[effect] {
			return nil, domain.E(domain.CodeInvalidInput, "toleration %q: want key[=value]:NoSchedule|PreferNoSchedule|NoExecute", part)
		}
		t := KubeToleration{Operator: "Exists", Effect: effect}
		if k, v, eq := strings.Cut(kv, "="); eq {
			t.Key, t.Value, t.Operator = k, v, "Equal"
		} else {
			t.Key = kv
		}
		if t.Key == "" || strings.ContainsAny(t.Key, " \t") || !kubeLabelOK.MatchString(t.Value) {
			return nil, domain.E(domain.CodeInvalidInput, "toleration %q: a key is required and the value must be a label value", part)
		}
		out = append(out, t)
	}
	return out, nil
}

// lostNodeTolerationSeconds bounds how long a lab pod stays bound to a node that stopped
// reporting (node.kubernetes.io/not-ready, unreachable): the node controller evicts it after this,
// so a lost lab node shows as lost lab pods within about a minute instead of the default five.
const lostNodeTolerationSeconds = 30

// placePod adds the lab node placement to a pod spec: the node selector, the lab tolerations and
// short tolerations for a lost node.
func (o KubeOptions) placePod(spec obj) {
	if len(o.NodeSelector) > 0 {
		sel := obj{}
		for k, v := range o.NodeSelector {
			sel[k] = v
		}
		spec["nodeSelector"] = sel
	}
	tol := []obj{}
	for _, t := range o.Tolerations {
		x := obj{"key": t.Key, "operator": t.Operator, "effect": t.Effect}
		if t.Operator == "Equal" {
			x["value"] = t.Value
		}
		tol = append(tol, x)
	}
	for _, k := range []string{"node.kubernetes.io/not-ready", "node.kubernetes.io/unreachable"} {
		tol = append(tol, obj{"key": k, "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": lostNodeTolerationSeconds})
	}
	spec["tolerations"] = tol
}

// tolerates reports whether one of the lab tolerations tolerates a taint.
func (o KubeOptions) tolerates(t corev1.Taint) bool {
	for _, x := range o.Tolerations {
		if x.Key != t.Key || (x.Effect != "" && x.Effect != string(t.Effect)) {
			continue
		}
		if x.Operator == "Exists" || x.Value == t.Value {
			return true
		}
	}
	return false
}

// dedicatedNode reports whether a node is a dedicated lab node: it carries every label of the lab
// node selector and a NoSchedule or NoExecute taint the lab tolerates (so pods that do not
// tolerate it, the control plane included, are kept off).
func (o KubeOptions) dedicatedNode(n *corev1.Node) bool {
	if len(o.NodeSelector) == 0 {
		return false
	}
	for k, v := range o.NodeSelector {
		if n.Labels[k] != v {
			return false
		}
	}
	for _, t := range n.Spec.Taints {
		if (t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute) && o.tolerates(t) {
			return true
		}
	}
	return false
}

// nodeReady reports whether a node reports Ready and accepts pods.
func nodeReady(n *corev1.Node) bool {
	if n.Spec.Unschedulable {
		return false
	}
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// refuseDedicated is the refusal of a lab on a profile that requires dedicated sandbox nodes.
func refuseDedicated(format string, args ...any) error {
	return domain.E(domain.CodeUnsupported, "dedicated lab nodes required (a Kubernetes namespace is not a security boundary): "+format, args...)
}

// checkDedicatedNodes runs before a lab is created when the profile requires dedicated sandbox
// nodes: the lab node selector and tolerations must be configured, at least one node must carry
// the selector's labels, every such node must be dedicated (tainted) and at least one must be
// Ready. Nothing is created when it refuses.
func (k *KubeRuntime) checkDedicatedNodes(ctx context.Context) error {
	o := k.Opts
	if !o.RequireDedicatedNodes {
		return nil
	}
	if len(o.NodeSelector) == 0 || len(o.Tolerations) == 0 {
		return refuseDedicated("no lab node selector and tolerations are configured (ROLLOUTLAB_KUBE_NODE_SELECTOR, ROLLOUTLAB_KUBE_NODE_TOLERATIONS)")
	}
	sel := k8slabels.SelectorFromSet(o.NodeSelector).String()
	nodes, err := k.Client.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return refuseDedicated("cannot list nodes %s: %v", sel, err)
	}
	if len(nodes.Items) == 0 {
		return refuseDedicated("no node carries the lab node labels %s", sel)
	}
	var shared, ready []string
	for i := range nodes.Items {
		n := &nodes.Items[i]
		switch {
		case !o.dedicatedNode(n):
			shared = append(shared, n.Name)
		case nodeReady(n):
			ready = append(ready, n.Name)
		}
	}
	if len(shared) > 0 {
		sort.Strings(shared)
		return refuseDedicated("node(s) %s carry the lab node labels %s but no NoSchedule/NoExecute taint the lab tolerates, so other workloads may share them", strings.Join(shared, ", "), sel)
	}
	if len(ready) == 0 {
		return domain.E(domain.CodeInconclusive, "no dedicated lab node (%s) is Ready and schedulable: lab infrastructure unavailable", sel)
	}
	return nil
}

// checkPlacement refuses a running lab pod that is not on a dedicated lab node.
func (k *KubeRuntime) checkPlacement(ctx context.Context, p *corev1.Pod) error {
	if !k.Opts.RequireDedicatedNodes {
		return nil
	}
	if p.Spec.NodeName == "" {
		return refuseDedicated("lab pod %s is not bound to a node", p.Name)
	}
	n, err := k.Client.CoreV1().Nodes().Get(ctx, p.Spec.NodeName, metav1.GetOptions{})
	if err != nil {
		return refuseDedicated("cannot read node %s of lab pod %s: %v", p.Spec.NodeName, p.Name, err)
	}
	if !k.Opts.dedicatedNode(n) {
		return refuseDedicated("lab pod %s was scheduled on node %s, which is not a dedicated lab node", p.Name, n.Name)
	}
	return nil
}

// LostChecker is implemented by runtimes on which lab members can be lost to the infrastructure
// (a Kubernetes node that stops reporting). LabLost returns an error naming the lost members, or
// nil. thorough asks it to wait for evidence the infrastructure may not have published yet; a
// session asks for it when its trace did not pass, so a failure caused by a lost node is recorded
// as an infrastructure error instead of a finding about the release (RL-T-29, RL-NFR-10).
type LostChecker interface {
	LabLost(ctx context.Context, l *Lab, thorough bool) error
}

// LabLost asks rt (or the runtime it wraps, through Unwrap() Runtime) whether the lab lost members.
func LabLost(ctx context.Context, rt Runtime, l *Lab, thorough bool) error {
	for rt != nil {
		if c, ok := rt.(LostChecker); ok {
			return c.LabLost(ctx, l, thorough)
		}
		u, ok := rt.(interface{ Unwrap() Runtime })
		if !ok {
			return nil
		}
		rt = u.Unwrap()
	}
	return nil
}

// NodeLeaseNamespace holds the kubelet heartbeat leases (one per node, renewed every 10 s).
const NodeLeaseNamespace = "kube-node-lease"

// nodeLostAfter is how long a node lease may go unrenewed before the node counts as lost; the
// kubelet renews it every 10 s and the node controller waits 40-50 s before marking the node.
var nodeLostAfter = 40 * time.Second

// LabLost reports lab pods the cluster lost: deleted or evicted pods, pods that stopped running,
// and pods on nodes that are not Ready. thorough also waits, for nodes that still look Ready, until
// their kubelet heartbeat lease is renewed (node alive) or goes stale for nodeLostAfter (node
// lost), so a node lost seconds ago is found before the node controller notices. Pods removed by
// the runtime itself (StopReplica, Kill) are no longer instances and are not reported.
func (k *KubeRuntime) LabLost(ctx context.Context, l *Lab, thorough bool) error {
	if l == nil || l.Network == "" {
		return nil
	}
	l.mu.Lock()
	var pods []string
	for _, in := range l.Instances {
		pods = append(pods, in.ID)
		if in.Proxy != nil {
			pods = append(pods, in.Proxy.ID)
		}
	}
	l.mu.Unlock()
	sort.Strings(pods)
	var lost []string
	nodes := map[string][]string{}
	for _, name := range pods {
		p, err := k.Client.CoreV1().Pods(l.Network).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			lost = append(lost, name+" (pod gone)")
			continue
		case err != nil:
			return domain.Wrap(domain.CodeInconclusive, err, "read lab pod %s", name)
		case p.DeletionTimestamp != nil:
			lost = append(lost, fmt.Sprintf("%s (being deleted on node %s)", name, p.Spec.NodeName))
			continue
		case p.Status.Phase != corev1.PodRunning:
			lost = append(lost, fmt.Sprintf("%s (phase %s%s)", name, p.Status.Phase, statusReason(p)))
			continue
		}
		if p.Spec.NodeName != "" {
			nodes[p.Spec.NodeName] = append(nodes[p.Spec.NodeName], name)
		}
	}
	names := make([]string, 0, len(nodes))
	for n := range nodes {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		node, err := k.Client.CoreV1().Nodes().Get(ctx, n, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			lost = append(lost, fmt.Sprintf("node %s deleted (pods %s)", n, strings.Join(nodes[n], ", ")))
			continue
		}
		if err != nil {
			// Without node read rights the pod checks above are all there is.
			continue
		}
		if !nodeHealthy(node) {
			lost = append(lost, fmt.Sprintf("node %s not Ready (pods %s)", n, strings.Join(nodes[n], ", ")))
			continue
		}
		if thorough {
			if why := k.nodeHeartbeatLost(ctx, n); why != "" {
				lost = append(lost, fmt.Sprintf("node %s %s (pods %s)", n, why, strings.Join(nodes[n], ", ")))
			}
		}
	}
	if len(lost) == 0 {
		return nil
	}
	return domain.E(domain.CodeInconclusive, "lab pods lost: %s", strings.Join(lost, "; "))
}

// statusReason is the reason and message of a pod status, if any.
func statusReason(p *corev1.Pod) string {
	if p.Status.Reason == "" && p.Status.Message == "" {
		return ""
	}
	return ", " + strings.TrimSpace(p.Status.Reason+" "+p.Status.Message)
}

// nodeHealthy reports whether a node's Ready condition is True (cordoning does not lose pods).
func nodeHealthy(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// nodeHeartbeatLost waits until the node's heartbeat lease is renewed after the call started
// (alive: "") or stays unrenewed for nodeLostAfter (lost: the reason). Without a readable lease it
// reports nothing.
func (k *KubeRuntime) nodeHeartbeatLost(ctx context.Context, node string) string {
	start := time.Now()
	for {
		ls, err := k.Client.CoordinationV1().Leases(NodeLeaseNamespace).Get(ctx, node, metav1.GetOptions{})
		if err != nil || ls.Spec.RenewTime == nil {
			return ""
		}
		renewed := ls.Spec.RenewTime.Time
		if !renewed.Before(start) {
			return ""
		}
		if age := time.Since(renewed); age >= nodeLostAfter {
			return fmt.Sprintf("heartbeat lost (lease not renewed for %s)", age.Round(time.Second))
		}
		if time.Since(start) > nodeLostAfter+k.poll() {
			return ""
		}
		if err := k.sleep(ctx); err != nil {
			return ""
		}
	}
}
