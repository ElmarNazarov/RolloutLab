package lab

import (
	"context"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	k8stesting "k8s.io/client-go/testing"
)

var _ ToolRunner = (*KubeRuntime)(nil)

// RL-FR-13, RL-FR-35, RL-NFR-12: the kube lab runs a migration tool job in a runner pod of its own
// under restricted Pod Security (user 65534, read-only root filesystem, no capabilities, no token,
// only memory emptyDirs writable), outside the lab network: a NetworkPolicy lets it reach only the
// lab database's port and nothing reach it. The job's files are unpacked, the fixed steps run in
// order, and the pod and policies are removed afterwards.
func TestKubeRuntimeRunTool(t *testing.T) {
	k, cs, ex := kubeFake(t, nil)
	ctx := context.Background()
	l, err := k.Up(ctx, warehouseManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	db := l.ByRole("database")
	var pods []*corev1.Pod
	var pols []*networkingv1.NetworkPolicy
	cs.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		switch o := a.(k8stesting.CreateAction).GetObject().(type) {
		case *corev1.Pod:
			pods = append(pods, o.DeepCopy())
		case *networkingv1.NetworkPolicy:
			pols = append(pols, o.DeepCopy())
		}
		return false, nil, nil
	})
	job := goodJob()
	res, err := k.RunTool(ctx, l, job)
	if err != nil || !res.OK || len(res.Steps) != 1 || strings.Contains(strings.Join(res.Steps[0].Argv, " "), LabSecretValue) {
		t.Fatalf("run: %v %+v", err, res)
	}
	if len(pods) != 1 || len(pols) != 2 {
		t.Fatalf("created %d pods and %d policies", len(pods), len(pols))
	}
	p := pods[0]
	s := p.Spec
	c := s.Containers[0]
	sc := c.SecurityContext
	if p.Namespace != l.Network || p.Labels[LabelRole] != "migration" || p.Labels[LabelNet] != "" || p.Labels[LabelPod] != p.Name {
		t.Fatalf("runner pod labels %v (namespace %s)", p.Labels, p.Namespace)
	}
	if c.Image != job.Image || c.ImagePullPolicy != corev1.PullNever || !slices.Equal(c.Command, []string{"sleep"}) || len(c.Env) != len(job.Env) {
		t.Fatalf("runner container %+v", c)
	}
	if s.AutomountServiceAccountToken == nil || *s.AutomountServiceAccountToken || s.HostNetwork || s.RestartPolicy != corev1.RestartPolicyNever ||
		sc == nil || *sc.RunAsUser != 65534 || *sc.RunAsGroup != 65534 || !*sc.RunAsNonRoot || !*sc.ReadOnlyRootFilesystem || *sc.AllowPrivilegeEscalation ||
		!slices.Equal(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault ||
		s.SecurityContext == nil || !*s.SecurityContext.RunAsNonRoot || s.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatalf("runner pod is not restricted: %+v", s)
	}
	mounts := map[string]bool{}
	for _, m := range c.VolumeMounts {
		mounts[m.MountPath] = true
	}
	if len(mounts) != 2 || !mounts["/tmp"] || !mounts[RunnerWorkDir] {
		t.Fatalf("writable paths %v", mounts)
	}
	for _, v := range s.Volumes {
		if v.EmptyDir == nil || v.EmptyDir.Medium != corev1.StorageMediumMemory || v.EmptyDir.SizeLimit == nil {
			t.Fatalf("volume %+v", v)
		}
	}
	byName := map[string]*networkingv1.NetworkPolicy{}
	for _, np := range pols {
		byName[np.Spec.PodSelector.MatchLabels[LabelPod]] = np
	}
	out, in := byName[p.Name], byName[db.ID]
	if out == nil || in == nil {
		t.Fatalf("policies select %v", byName)
	}
	port := intstr.FromInt32(5432)
	if !slices.Equal(out.Spec.PolicyTypes, []networkingv1.PolicyType{"Ingress", "Egress"}) || len(out.Spec.Ingress) != 0 || len(out.Spec.Egress) != 1 ||
		len(out.Spec.Egress[0].To) != 1 || out.Spec.Egress[0].To[0].PodSelector.MatchLabels[LabelPod] != db.ID || out.Spec.Egress[0].To[0].IPBlock != nil ||
		out.Spec.Egress[0].To[0].NamespaceSelector != nil || len(out.Spec.Egress[0].Ports) != 1 || *out.Spec.Egress[0].Ports[0].Port != port {
		t.Fatalf("runner policy %+v", out.Spec)
	}
	if !slices.Equal(in.Spec.PolicyTypes, []networkingv1.PolicyType{"Ingress"}) || len(in.Spec.Ingress) != 1 || len(in.Spec.Ingress[0].From) != 1 ||
		in.Spec.Ingress[0].From[0].PodSelector.MatchLabels[LabelPod] != p.Name || *in.Spec.Ingress[0].Ports[0].Port != port {
		t.Fatalf("database ingress policy %+v", in.Spec)
	}
	var runnerCalls []string
	for _, call := range ex.calls {
		if strings.HasPrefix(call, l.Network+"/"+p.Name+"/main:") {
			runnerCalls = append(runnerCalls, strings.TrimPrefix(call, l.Network+"/"+p.Name+"/main:"))
		}
	}
	if len(runnerCalls) != 2 || runnerCalls[0] != "tar -x -f - -C "+RunnerWorkDir || !strings.HasPrefix(runnerCalls[1], "flyway ") {
		t.Fatalf("runner execs %v", runnerCalls)
	}
	left, _ := cs.CoreV1().Pods(l.Network).List(ctx, metav1.ListOptions{LabelSelector: LabelRole + "=migration"})
	lp, _ := cs.NetworkingV1().NetworkPolicies(l.Network).List(ctx, metav1.ListOptions{})
	if len(left.Items) != 0 || len(lp.Items) != 2 {
		t.Fatalf("leftovers: %d runner pods, %d policies (want only the 2 lab policies)", len(left.Items), len(lp.Items))
	}

	// A failing step ends the job: later steps never run, the result is not OK, cleanup happens.
	ex.code = func(pod string, argv []string) int {
		if argv[0] == ToolAlembic && slices.Contains(argv, "stamp") {
			return 1
		}
		return 0
	}
	aj := ToolJob{Tool: ToolAlembic, Image: job.Image, Env: AlembicEnv(), Steps: AlembicUpgradeSteps([]string{"b2"}, "c3"),
		Files: AlembicFiles(EnginePostgres, db.Host, "c3.py", []byte("revision = 'c3'"), []string{"b2"})}
	res, err = k.RunTool(ctx, l, aj)
	if err != nil || res.OK || len(res.Steps) != 1 || res.Steps[0].ExitCode != 1 {
		t.Fatalf("failing step: %v %+v", err, res)
	}
	if left, _ = cs.CoreV1().Pods(l.Network).List(ctx, metav1.ListOptions{LabelSelector: LabelRole + "=migration"}); len(left.Items) != 0 {
		t.Fatal("runner pod left after a failing step")
	}

	// An invalid job is refused before anything is created.
	before := len(cs.Actions())
	bad := job
	bad.Steps = [][]string{{"sh", "-c", "flyway migrate"}}
	if _, err := k.RunTool(ctx, l, bad); err == nil {
		t.Fatal("shell step accepted")
	}
	for _, a := range cs.Actions()[before:] {
		if a.GetVerb() == "create" {
			t.Fatalf("created %s for an invalid job", a.GetResource().Resource)
		}
	}
}

// RL-FR-13, RL-FR-35: a runner pod that cannot start is an infrastructure error, not a migration
// failure, and leaves no pod or policy behind.
func TestKubeRuntimeRunToolStartFailure(t *testing.T) {
	k, cs, _ := kubeFake(t, func(p *corev1.Pod) {
		if p.Labels[LabelRole] == "migration" {
			p.Status.Phase = corev1.PodPending
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImageNeverPull"}}}}
		}
	})
	ctx := context.Background()
	l, err := k.Up(ctx, warehouseManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := k.RunTool(ctx, l, goodJob()); err == nil || res != nil {
		t.Fatalf("unstartable runner: %+v %v", res, err)
	}
	left, _ := cs.CoreV1().Pods(l.Network).List(ctx, metav1.ListOptions{LabelSelector: LabelRole + "=migration"})
	lp, _ := cs.NetworkingV1().NetworkPolicies(l.Network).List(ctx, metav1.ListOptions{})
	if len(left.Items) != 0 || len(lp.Items) != 2 {
		t.Fatalf("leftovers: %d runner pods, %d policies", len(left.Items), len(lp.Items))
	}
}
