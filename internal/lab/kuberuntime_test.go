package lab

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// fakeExec records execs and answers with a configurable exit code.
type fakeExec struct {
	mu    sync.Mutex
	calls []string
	code  func(pod string, argv []string) int
}

func (f *fakeExec) Exec(_ context.Context, ns, pod, container string, argv []string, _ []byte) (*ExecResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, ns+"/"+pod+"/"+container+":"+strings.Join(argv, " "))
	f.mu.Unlock()
	c := 0
	if f.code != nil {
		c = f.code(pod, argv)
	}
	return &ExecResult{ExitCode: c}, nil
}

// kubeFake returns a runtime on a fake API server whose pods start Running with an IP unless
// status overrides the status of a pod by name.
func kubeFake(t *testing.T, status func(*corev1.Pod)) (*KubeRuntime, *fake.Clientset, *fakeExec) {
	t.Helper()
	cs := fake.NewSimpleClientset()
	n := 0
	cs.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		p := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		n++
		p.Status.Phase = corev1.PodRunning
		p.Status.PodIP = fmt.Sprintf("10.244.1.%d", n)
		if status != nil {
			status(p)
		}
		return false, nil, nil
	})
	ex := &fakeExec{}
	return &KubeRuntime{Client: cs, Executor: ex, ReadyTimeout: 2 * time.Second, PollInterval: 5 * time.Millisecond,
		Opts: KubeOptions{WorkerNamespace: "rolloutlab", WorkerLabels: map[string]string{"app.kubernetes.io/name": "rolloutlab-worker"}}}, cs, ex
}

// RL-FR-35: Up creates a namespace of its own with restricted Pod Security, default-deny and
// lab-network policies, a quota, and starts infrastructure (ready only when it answers a query).
func TestKubeRuntimeUpIsolatedNamespace(t *testing.T) {
	k, cs, ex := kubeFake(t, nil)
	m := warehouseManifest(t)
	ctx := context.Background()
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := cs.CoreV1().Namespaces().Get(ctx, l.Network, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ns.Name != KubeNamespace(m.LabID) || ns.Labels["pod-security.kubernetes.io/enforce"] != "restricted" || ns.Labels[LabelLease] == "" {
		t.Fatalf("namespace: %s %v", ns.Name, ns.Labels)
	}
	pols, _ := cs.NetworkingV1().NetworkPolicies(ns.Name).List(ctx, metav1.ListOptions{})
	byName := map[string]networkingv1.NetworkPolicy{}
	for _, p := range pols.Items {
		byName[p.Name] = p
	}
	deny, ok := byName["lab-default-deny"]
	if !ok || len(deny.Spec.PodSelector.MatchLabels) != 0 || len(deny.Spec.Ingress)+len(deny.Spec.Egress) != 0 || len(deny.Spec.PolicyTypes) != 2 {
		t.Fatalf("default deny: %+v", deny.Spec)
	}
	iso := byName["lab-isolation"]
	if iso.Spec.PodSelector.MatchLabels[LabelNet] != "on" {
		t.Fatalf("lab network policy selects %v", iso.Spec.PodSelector)
	}
	worker := false
	for _, peer := range iso.Spec.Ingress[0].From {
		if peer.NamespaceSelector != nil && peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "rolloutlab" &&
			peer.PodSelector.MatchLabels["app.kubernetes.io/name"] == "rolloutlab-worker" {
			worker = true
		}
		if peer.IPBlock != nil {
			t.Fatalf("lab ingress from an IP block: %+v", peer)
		}
	}
	if !worker {
		t.Fatalf("worker cannot reach the lab: %+v", iso.Spec.Ingress)
	}
	for _, e := range iso.Spec.Egress {
		for _, to := range e.To {
			if to.IPBlock != nil {
				t.Fatalf("lab egress to an IP block: %+v", to)
			}
		}
	}
	if _, err := cs.CoreV1().ResourceQuotas(ns.Name).Get(ctx, "lab-quota", metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
	db := l.ByRole("database")
	if db == nil || db.Host == "" || db.Alias != DBHost {
		t.Fatalf("database instance: %+v", db)
	}
	if !strings.HasPrefix(l.WorkerDSN(), "postgresql://app:") || !strings.Contains(l.WorkerDSN(), db.Host+":5432") {
		t.Fatalf("worker DSN %s", l.WorkerDSN())
	}
	if _, err := cs.CoreV1().Services(ns.Name).Get(ctx, DBHost, metav1.GetOptions{}); err != nil {
		t.Fatalf("database service: %v", err)
	}
	joined := strings.Join(ex.calls, "\n")
	if !strings.Contains(joined, "pg_isready") || !strings.Contains(joined, "select 1") {
		t.Fatalf("database readiness not probed: %v", ex.calls)
	}
	pods, _ := cs.CoreV1().Pods(ns.Name).List(ctx, metav1.ListOptions{})
	if len(pods.Items) != 1 {
		t.Fatalf("Up must start only infrastructure, got %d pods", len(pods.Items))
	}
	if err := k.Down(ctx, l); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Namespaces().Get(ctx, ns.Name, metav1.GetOptions{}); err == nil {
		t.Fatal("namespace survived Down")
	}
}

// RL-FR-35, RL-NFR-12: every lab pod is admissible under restricted Pod Security and carries the
// writable paths of the Docker lab, no service account token and the configured image user.
func TestKubeRuntimePodsRestricted(t *testing.T) {
	k, cs, _ := kubeFake(t, nil)
	k.Opts.ImageUsers = map[string]KubeIDs{"postgres": {UID: 70, GID: 70}}
	m := warehouseManifest(t)
	ctx := context.Background()
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.StartReplica(ctx, l, "api-new", 0); err != nil {
		t.Fatal(err)
	}
	pods, _ := cs.CoreV1().Pods(l.Network).List(ctx, metav1.ListOptions{})
	for _, p := range pods.Items {
		s := p.Spec
		if s.AutomountServiceAccountToken == nil || *s.AutomountServiceAccountToken || s.HostNetwork || s.HostPID || s.HostIPC {
			t.Errorf("%s: host access or token: %+v", p.Name, s)
		}
		c := s.Containers[0]
		sc := c.SecurityContext
		if sc == nil || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation || sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot ||
			sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" ||
			len(sc.Capabilities.Add) != 0 || sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
			t.Errorf("%s violates restricted: %+v", p.Name, sc)
		}
		if c.ImagePullPolicy != corev1.PullNever {
			t.Errorf("%s pull policy %s", p.Name, c.ImagePullPolicy)
		}
		for _, v := range s.Volumes {
			if v.EmptyDir == nil || v.EmptyDir.SizeLimit == nil || v.EmptyDir.Medium != corev1.StorageMediumMemory {
				t.Errorf("%s: volume %s is not a size-capped memory emptyDir", p.Name, v.Name)
			}
		}
		decl, _ := l.Decl(map[bool]string{true: DBHost, false: "api-new"}[p.Labels[LabelRole] == "database"])
		want := writablePaths(decl, kubeImageVolumes(decl))
		got := map[string]bool{}
		for _, vm := range c.VolumeMounts {
			got[vm.MountPath] = true
		}
		for path := range want {
			if !got[path] {
				t.Errorf("%s: writable path %s missing (have %v)", p.Name, path, got)
			}
		}
		if len(got) != len(want) {
			t.Errorf("%s: writable paths %v, want %v", p.Name, got, want)
		}
		if p.Labels[LabelRole] == "database" {
			if *sc.RunAsUser != 70 || *sc.RunAsGroup != 70 || *s.SecurityContext.FSGroup != 70 {
				t.Errorf("database ignores the configured image user: %+v", sc)
			}
		} else if sc.RunAsUser != nil {
			t.Errorf("application pod forced to uid %d without configuration", *sc.RunAsUser)
		}
	}
}

// RL-FR-35: configured image users are matched by repository, reference or digest; infrastructure
// without configuration runs as DefaultInfraIDs; malformed or root configuration is refused.
func TestKubeImageUsersConfigurable(t *testing.T) {
	u, err := ParseImageUsers("postgres=70:70, docker.io/bitnami/redis=1001:0,sha256:" + strings.Repeat("a", 64) + "=2000:2000")
	if err != nil {
		t.Fatal(err)
	}
	o := KubeOptions{ImageUsers: u}
	cases := []struct {
		c    ContainerDecl
		want KubeIDs
		set  bool
	}{
		{ContainerDecl{Role: "database", Image: fakeDigest, ImageRef: "postgres:17.6-bookworm"}, KubeIDs{70, 70}, true},
		{ContainerDecl{Role: "cache", Image: fakeDigest, ImageRef: "docker.io/bitnami/redis:7.4"}, KubeIDs{1001, 0}, true},
		{ContainerDecl{Role: "service", Image: "sha256:" + strings.Repeat("a", 64), ImageRef: "app:v1"}, KubeIDs{2000, 2000}, true},
		{ContainerDecl{Role: "broker", Image: fakeDigest, ImageRef: "rabbitmq:4"}, DefaultInfraIDs, true},
		{ContainerDecl{Role: "service", Image: fakeDigest, ImageRef: "app:v2"}, KubeIDs{}, false},
	}
	for _, tc := range cases {
		got, set := o.idsFor(tc.c)
		if got != tc.want || set != tc.set {
			t.Errorf("%s: got %v %v, want %v %v", tc.c.ImageRef, got, set, tc.want, tc.set)
		}
	}
	for _, bad := range []string{"postgres=0:0", "postgres=70", "=1:1", "postgres=a:b", "postgres=-1:5", "postgres=1:-1"} {
		if _, err := ParseImageUsers(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	o2, err := KubeOptionsFromEnv(func(k string) string {
		return map[string]string{"ROLLOUTLAB_KUBE_IMAGE_USERS": "redis=999:1000", "ROLLOUTLAB_KUBE_WORKER_NAMESPACE": "rl-system"}[k]
	})
	if err != nil || o2.ImageUsers["redis"] != (KubeIDs{999, 1000}) || o2.WorkerNamespace != "rl-system" || o2.WorkerLabels["app.kubernetes.io/name"] != "rolloutlab-worker" {
		t.Fatalf("from env: %+v %v", o2, err)
	}
	if _, err := KubeOptionsFromEnv(func(k string) string {
		return map[string]string{"ROLLOUTLAB_KUBE_PULL_POLICY": "Always"}[k]
	}); err == nil {
		t.Fatal("pull policy Always accepted: lab pods never pull from outside")
	}
}

// RL-FR-11, RL-FR-35: Docker and kube labs give a container the same writable paths and caps.
func TestWritablePathsAlignedAcrossRuntimes(t *testing.T) {
	m := warehouseManifest(t)
	m.Containers = append(m.Containers,
		ContainerDecl{Name: "queue", Image: "rabbitmq@sha256:" + strings.Repeat("b", 64), Role: "broker", MemoryMB: 1024, Tmpfs: []string{"/tmp"}},
		ContainerDecl{Name: "redis", Image: "redis@sha256:" + strings.Repeat("c", 64), Role: "cache", MemoryMB: 1024, Tmpfs: []string{"/tmp", "/srv/cache"}})
	l := &Lab{ID: "lab-1", Network: "rl-lab-1", Manifest: m, Instances: map[string]*Instance{}}
	for _, c := range m.Containers {
		vols := kubeImageVolumes(c)
		docker := containerSpec(l, c, 0, []string{c.Name}, vols).Tmpfs
		pod := kubePod(m, c, 0, "", KubeOptions{})
		spec := pod["spec"].(obj)
		sizes := map[string]string{}
		for _, v := range asSlice(spec["volumes"]) {
			sizes[v["name"].(string)] = v["emptyDir"].(obj)["sizeLimit"].(string)
		}
		kube := map[string]string{}
		for _, mnt := range asSlice(spec["containers"].([]obj)[0]["volumeMounts"]) {
			kube[mnt["mountPath"].(string)] = sizes[mnt["name"].(string)]
		}
		if len(kube) != len(docker) {
			t.Errorf("%s: kube %v, docker %v", c.Name, kube, docker)
		}
		for p, mb := range docker {
			if kube[p] != fmt.Sprintf("%dMi", mb) {
				t.Errorf("%s: %s is %q in kube, %d MiB in docker", c.Name, p, kube[p], mb)
			}
		}
		for _, p := range labScratchDirs {
			if _, ok := docker[p]; !ok {
				t.Errorf("%s: scratch dir %s not writable", c.Name, p)
			}
		}
	}
}

// RL-FR-12, RL-FR-35: replicas get the in-lab names of the Docker lab as headless services;
// stopping a replica removes its pod before returning.
func TestKubeRuntimeReplicasAndAliases(t *testing.T) {
	k, cs, _ := kubeFake(t, nil)
	ctx := context.Background()
	l, err := k.Up(ctx, warehouseManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	in, err := k.StartReplica(ctx, l, "api-old", 1)
	if err != nil {
		t.Fatal(err)
	}
	if in.Alias != "api-old-1" || strings.Join(in.Aliases, ",") != "api-old-1,api-old,api" || in.Host == "" || in.Port != 8000 {
		t.Fatalf("instance: %+v", in)
	}
	for _, svc := range in.Aliases {
		s, err := cs.CoreV1().Services(l.Network).Get(ctx, svc, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("service %s: %v", svc, err)
		}
		if s.Spec.ClusterIP != "None" || len(s.Spec.Selector) == 0 {
			t.Fatalf("service %s: %+v", svc, s.Spec)
		}
	}
	p, _ := cs.CoreV1().Pods(l.Network).Get(ctx, in.ID, metav1.GetOptions{})
	if p.Labels[LabelAlias] != "api-old-1" || p.Labels[LabelService] != "api" || p.Labels[LabelVersion] != "old" {
		t.Fatalf("pod labels %v", p.Labels)
	}
	if reps := l.Replicas("api", "old"); len(reps) != 1 || reps[0] != in {
		t.Fatalf("replicas %v", reps)
	}
	if err := k.StopReplica(ctx, l, in); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Pods(l.Network).Get(ctx, in.ID, metav1.GetOptions{}); err == nil || len(l.Replicas("api", "")) != 0 {
		t.Fatal("stopped replica still present")
	}
	if _, err := k.StartReplica(ctx, l, "nope", 0); err == nil {
		t.Fatal("unknown container accepted")
	}
}

// RL-FR-19: a partition takes the pod off the lab network (only default-deny selects it) and heal
// puts it back; freezing is UNSUPPORTED on Kubernetes, never a silent no-op.
func TestKubeRuntimePartitionHealFreeze(t *testing.T) {
	k, cs, _ := kubeFake(t, nil)
	ctx := context.Background()
	l, err := k.Up(ctx, warehouseManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	in, err := k.StartReplica(ctx, l, "api-new", 0)
	if err != nil {
		t.Fatal(err)
	}
	net := func() string {
		p, _ := cs.CoreV1().Pods(l.Network).Get(ctx, in.ID, metav1.GetOptions{})
		return p.Labels[LabelNet]
	}
	if net() != "on" {
		t.Fatalf("new pod not on the lab network: %q", net())
	}
	if err := k.Partition(ctx, l, in); err != nil || net() != "off" {
		t.Fatalf("partition: %v %q", err, net())
	}
	if err := k.Heal(ctx, l, in); err != nil || net() != "on" {
		t.Fatalf("heal: %v %q", err, net())
	}
	// Without a delay proxy in front of it, a stall cannot be injected on the kube lab: UNSUPPORTED
	// with the reason, never skipped.
	for _, f := range []func(context.Context, *Lab, *Instance) error{k.Freeze, k.Thaw} {
		if err := f(ctx, l, in); domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "delay proxy") {
			t.Fatalf("freeze/thaw of an unproxied pod must be UNSUPPORTED with the reason, got %v", err)
		}
	}
}

// RL-FR-19, RL-FR-35: the kube lab stalls a target by switching its delay proxy pod to mode stall
// (every forwarded chunk is held) and releases it with mode forward, both by a fixed argv exec; a
// proxy that refuses the mode is an error (never reported as stalled); the runtime declares that
// its stalls go through the proxy, also behind wrapping runtimes.
func TestKubeRuntimeStallThroughProxy(t *testing.T) {
	k, _, ex := kubeFake(t, nil)
	k.Opts.ProxyImage = "rolloutlab/rolloutlab:dev"
	ctx := context.Background()
	m := warehouseManifest(t)
	for i := range m.Containers {
		if m.Containers[i].Name == "api-new" {
			m.Containers[i].LatencyProxy = true
		}
	}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	in, err := k.StartReplica(ctx, l, "api-new", 0)
	if err != nil || in.Proxy == nil {
		t.Fatalf("proxied replica: %v %+v", err, in)
	}
	if err := k.Freeze(ctx, l, in); err != nil {
		t.Fatal(err)
	}
	if last := ex.calls[len(ex.calls)-1]; last != l.Network+"/"+in.Proxy.ID+"/main:"+DefaultProxyCommand+" mode stall" {
		t.Fatalf("stall exec %s", last)
	}
	if err := k.Thaw(ctx, l, in); err != nil {
		t.Fatal(err)
	}
	if last := ex.calls[len(ex.calls)-1]; last != l.Network+"/"+in.Proxy.ID+"/main:"+DefaultProxyCommand+" mode forward" {
		t.Fatalf("release exec %s", last)
	}
	ex.code = func(pod string, argv []string) int {
		if len(argv) > 1 && argv[1] == "mode" {
			return 2
		}
		return 0
	}
	if err := k.Freeze(ctx, l, in); err == nil || domain.CodeOf(err) == domain.CodeUnsupported {
		t.Fatalf("a refused stall must be an error, got %v", err)
	}
	if !StallsThroughProxy(k) || StallsThroughProxy(&DockerRuntime{}) || StallsThroughProxy(nil) {
		t.Fatal("stall mode per runtime")
	}
	if !StallsThroughProxy(wrappedRuntime{k}) || StallsThroughProxy(wrappedRuntime{&DockerRuntime{}}) {
		t.Fatal("a wrapping runtime must report the stall mode of the runtime it wraps")
	}
}

// wrappedRuntime wraps a runtime like the campaign's note collector does.
type wrappedRuntime struct{ Runtime }

func (w wrappedRuntime) Unwrap() Runtime { return w.Runtime }

// RL-FR-11: a pod that cannot start (image not on the node, crash) fails Up with the reason and
// the lab is torn down; infrastructure that never answers is INCONCLUSIVE, not ready.
func TestKubeRuntimeStartFailures(t *testing.T) {
	k, cs, _ := kubeFake(t, func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodPending
		p.Status.PodIP = ""
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "main", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImageNeverPull", Message: "image not present"}}}}
	})
	ctx := context.Background()
	m := warehouseManifest(t)
	if _, err := k.Up(ctx, m); err == nil || !strings.Contains(err.Error(), "ErrImageNeverPull") {
		t.Fatalf("missing image: %v", err)
	}
	if _, err := cs.CoreV1().Namespaces().Get(ctx, KubeNamespace(m.LabID), metav1.GetOptions{}); err == nil {
		t.Fatal("failed Up left its namespace")
	}
	k2, _, ex := kubeFake(t, nil)
	ex.code = func(string, []string) int { return 2 }
	k2.ReadyTimeout = 50 * time.Millisecond
	if _, err := k2.Up(ctx, m); domain.CodeOf(err) != domain.CodeInconclusive {
		t.Fatalf("database never ready: %v", err)
	}
	k3, _, _ := kubeFake(t, func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodFailed
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "main", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}}}
	})
	if _, err := k3.Up(ctx, m); err == nil || !strings.Contains(err.Error(), "exit 1") {
		t.Fatalf("crashed database: %v", err)
	}
	bad := m
	bad.Containers = append([]ContainerDecl(nil), m.Containers...)
	bad.Containers[0].Image = "postgres:17"
	if _, err := k.Up(ctx, bad); err == nil {
		t.Fatal("unpinned image accepted")
	}
}

// RL-NFR-10, RL-FR-34: a namespace with a live lease is never removed by Up; an expired one is
// replaced; a namespace that is not a lab is never touched.
func TestKubeRuntimeStaleLab(t *testing.T) {
	k, cs, _ := kubeFake(t, nil)
	ctx := context.Background()
	m := warehouseManifest(t)
	ns := KubeNamespace(m.LabID)
	mk := func(labels map[string]string) {
		_ = cs.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{})
		if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: labels}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	live := fmt.Sprint(time.Now().Add(time.Hour).Unix())
	mk(map[string]string{LabelLab: "x", LabelLease: live})
	if _, err := k.Up(ctx, m); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("live lab: %v", err)
	}
	mk(map[string]string{"team": "payments"})
	if _, err := k.Up(ctx, m); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("foreign namespace: %v", err)
	}
	if got, _ := cs.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); got.Labels["team"] != "payments" {
		t.Fatal("foreign namespace changed")
	}
	mk(map[string]string{LabelLab: "x", LabelLease: fmt.Sprint(time.Now().Add(-time.Hour).Unix())})
	if _, err := k.Up(ctx, m); err != nil {
		t.Fatalf("expired lab not replaced: %v", err)
	}
	if err := k.Down(ctx, &Lab{ID: "x", Network: "kube-system"}); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("Down outside a lab namespace: %v", err)
	}
}

// RL-NFR-10, RL-FR-34: the reaper deletes lab namespaces of finished campaigns and expired leases,
// keeps active ones, and never touches namespaces it did not create.
func TestKubeRuntimeReapOwned(t *testing.T) {
	k, cs, _ := kubeFake(t, nil)
	ctx := context.Background()
	now := time.Now()
	add := func(name, lab string, lease time.Time) {
		_, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name,
			Labels: map[string]string{LabelLab: kubeLabelValue(lab), LabelLease: fmt.Sprint(lease.Unix())}, Annotations: map[string]string{LabelLab: lab}}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}
	add("rl-expired", "expired", now.Add(-time.Minute))
	add("rl-active", "active", now.Add(-time.Minute))
	add("rl-finished", "finished", now.Add(time.Hour))
	add("rl-live", "live", now.Add(time.Hour))
	add("payments", "payments", now.Add(-time.Hour))
	listed := false
	cs.PrependReactor("list", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) { listed = true; return false, nil, nil })
	got, err := k.ReapOwned(ctx, now, func(id string) Ownership {
		if !listed {
			t.Error("ownership consulted before listing")
		}
		return map[string]Ownership{"active": OwnerActive, "finished": OwnerFinished}[id]
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "expired,finished" {
		t.Fatalf("reaped %v", got)
	}
	for _, keep := range []string{"rl-active", "rl-live", "payments"} {
		if _, err := cs.CoreV1().Namespaces().Get(ctx, keep, metav1.GetOptions{}); err != nil {
			t.Errorf("%s removed", keep)
		}
	}
}

// RL-FR-35: logs and exec go to the pod's main container inside the lab namespace only.
func TestKubeRuntimeExecAndLogs(t *testing.T) {
	k, _, ex := kubeFake(t, nil)
	ctx := context.Background()
	l, err := k.Up(ctx, warehouseManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	db := l.ByRole("database")
	if _, err := k.Exec(ctx, l, db, []string{"pg_dump", "-U", DBUser}, nil); err != nil {
		t.Fatal(err)
	}
	if last := ex.calls[len(ex.calls)-1]; last != l.Network+"/"+db.ID+"/main:pg_dump -U app" {
		t.Fatalf("exec %s", last)
	}
	if _, err := k.Logs(ctx, l, db); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Exec(ctx, &Lab{Network: "default"}, db, []string{"id"}, nil); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("exec outside a lab namespace: %v", err)
	}
	k.Executor = nil
	if _, err := k.Exec(ctx, l, db, []string{"id"}, nil); err == nil {
		t.Fatal("exec without executor succeeded")
	}
	var _ Runtime = k
	var _ Reaper = k
	_ = errors.New
}

// RL-FR-35: with a runner role, every lab namespace binds it to the worker's service account
// before anything else is created (a Forbidden right after the binding is retried), and lab pods
// land on the configured lab nodes.
func TestKubeRuntimeRunnerRoleBinding(t *testing.T) {
	k, cs, _ := kubeFake(t, nil)
	k.Opts.RunnerRole = "rolloutlab-lab-runner"
	k.Opts.RunnerServiceAccount = "rolloutlab/rolloutlab-worker"
	k.Opts.NodeSelector = map[string]string{"rolloutlab.io/lab": "true"}
	denied := 0
	cs.PrependReactor("create", "networkpolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
		if denied == 0 {
			denied++
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "networking.k8s.io", Resource: "networkpolicies"}, "x", errors.New("not yet"))
		}
		return false, nil, nil
	})
	var order []string
	cs.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		order = append(order, a.GetResource().Resource)
		return false, nil, nil
	})
	ctx := context.Background()
	l, err := k.Up(ctx, warehouseManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(order) < 2 || order[0] != "namespaces" || order[1] != "rolebindings" {
		t.Fatalf("create order %v", order)
	}
	rb, err := cs.RbacV1().RoleBindings(l.Network).Get(ctx, "lab-runner", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rb.RoleRef.Kind != "ClusterRole" || rb.RoleRef.Name != "rolloutlab-lab-runner" || len(rb.Subjects) != 1 ||
		rb.Subjects[0].Namespace != "rolloutlab" || rb.Subjects[0].Name != "rolloutlab-worker" {
		t.Fatalf("role binding %+v", rb)
	}
	pods, _ := cs.CoreV1().Pods(l.Network).List(ctx, metav1.ListOptions{})
	if len(pods.Items) == 0 || pods.Items[0].Spec.NodeSelector["rolloutlab.io/lab"] != "true" {
		t.Fatalf("lab pods not on lab nodes: %+v", pods.Items)
	}
	if _, err := KubeOptionsFromEnv(func(k string) string {
		return map[string]string{"ROLLOUTLAB_KUBE_RUNNER_ROLE": "r", "ROLLOUTLAB_KUBE_RUNNER_SERVICE_ACCOUNT": "no-slash"}[k]
	}); err == nil {
		t.Fatal("malformed runner service account accepted")
	}
	o, err := KubeOptionsFromEnv(func(k string) string {
		return map[string]string{"ROLLOUTLAB_KUBE_NODE_SELECTOR": "rolloutlab.io/lab=true"}[k]
	})
	if err != nil || o.NodeSelector["rolloutlab.io/lab"] != "true" {
		t.Fatalf("node selector from env: %+v %v", o, err)
	}
}

// RL-FR-19, RL-FR-35: a delay fault target starts behind a restricted delay proxy pod that holds
// its in-lab names and forwards to the target pod; latency is set by exec on the proxy; partition
// and stop act on both pods.
func TestKubeRuntimeDelayProxy(t *testing.T) {
	k, cs, ex := kubeFake(t, nil)
	k.Opts.ProxyImage = "rolloutlab/rolloutlab:dev"
	ctx := context.Background()
	m := warehouseManifest(t)
	for i := range m.Containers {
		if m.Containers[i].Name == "api-new" {
			m.Containers[i].LatencyProxy = true
		}
	}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	in, err := k.StartReplica(ctx, l, "api-new", 0)
	if err != nil {
		t.Fatal(err)
	}
	if in.Proxy == nil || in.ProxyError != "" || in.Proxy.Host == "" || in.Proxy.Host == in.Host {
		t.Fatalf("no proxy: %+v", in)
	}
	target, _ := cs.CoreV1().Pods(l.Network).Get(ctx, in.ID, metav1.GetOptions{})
	for _, key := range []string{LabelAlias, LabelService, LabelVersion, "app"} {
		if _, ok := target.Labels[key]; ok {
			t.Errorf("proxied target still carries name label %s: %v", key, target.Labels)
		}
	}
	px, err := cs.CoreV1().Pods(l.Network).Get(ctx, in.Proxy.ID, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if px.Labels[LabelAlias] != "api-new-0" || px.Labels[LabelService] != "api" || px.Labels[LabelRole] != RoleProxy || px.Labels[LabelNet] != "on" {
		t.Fatalf("proxy labels %v", px.Labels)
	}
	c := px.Spec.Containers[0]
	sc := c.SecurityContext
	if c.Image != "rolloutlab/rolloutlab:dev" || c.Command[0] != DefaultProxyCommand || strings.Join(c.Args, " ") != "serve -route 8000="+in.Host+":8000" {
		t.Fatalf("proxy container %+v", c)
	}
	if *sc.RunAsUser != 65534 || !*sc.ReadOnlyRootFilesystem || *sc.AllowPrivilegeEscalation || sc.Capabilities.Drop[0] != "ALL" ||
		px.Spec.AutomountServiceAccountToken == nil || *px.Spec.AutomountServiceAccountToken {
		t.Fatalf("proxy not restricted: %+v", sc)
	}
	if err := k.SetLatency(ctx, l, in, 200, 20); err != nil {
		t.Fatal(err)
	}
	if last := ex.calls[len(ex.calls)-1]; last != l.Network+"/"+in.Proxy.ID+"/main:"+DefaultProxyCommand+" set -latency-ms 200 -jitter-ms 20" {
		t.Fatalf("set latency exec %s", last)
	}
	if err := k.SetLatency(ctx, l, in, -1, 0); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("negative latency: %v", err)
	}
	if err := k.Partition(ctx, l, in); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{in.ID, in.Proxy.ID} {
		p, _ := cs.CoreV1().Pods(l.Network).Get(ctx, id, metav1.GetOptions{})
		if p.Labels[LabelNet] != "off" {
			t.Fatalf("%s not partitioned", id)
		}
	}
	if err := k.Heal(ctx, l, in); err != nil {
		t.Fatal(err)
	}
	if err := k.StopReplica(ctx, l, in); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Pods(l.Network).Get(ctx, in.Proxy.ID, metav1.GetOptions{}); err == nil {
		t.Fatal("proxy pod outlived its target")
	}
	// A pod without a proxy: delay is UNSUPPORTED with the reason.
	old, err := k.StartReplica(ctx, l, "api-old", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.SetLatency(ctx, l, old, 100, 0); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("unproxied delay: %v", err)
	}
}

// RL-FR-19: without a proxy image, or with a proxy that never listens, the target runs unproxied
// with its in-lab names and delay faults are UNSUPPORTED with the reason, never a silent no-op.
func TestKubeRuntimeDelayProxyUnavailable(t *testing.T) {
	ctx := context.Background()
	m := warehouseManifest(t)
	for i := range m.Containers {
		if m.Containers[i].Name == "api-new" {
			m.Containers[i].LatencyProxy = true
		}
	}
	k, cs, _ := kubeFake(t, nil)
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	in, err := k.StartReplica(ctx, l, "api-new", 0)
	if err != nil {
		t.Fatal(err)
	}
	if in.Proxy != nil || !strings.Contains(in.ProxyError, "ROLLOUTLAB_KUBE_PROXY_IMAGE") {
		t.Fatalf("instance %+v", in)
	}
	if err := k.SetLatency(ctx, l, in, 100, 0); domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "ROLLOUTLAB_KUBE_PROXY_IMAGE") {
		t.Fatalf("delay without proxy image: %v", err)
	}
	if p, _ := cs.CoreV1().Pods(l.Network).Get(ctx, in.ID, metav1.GetOptions{}); p.Labels[LabelAlias] != "api-new-0" {
		t.Fatalf("unproxied target lost its names: %v", p.Labels)
	}

	prev := proxyReadyTimeout
	proxyReadyTimeout = 30 * time.Millisecond
	t.Cleanup(func() { proxyReadyTimeout = prev })
	k2, cs2, ex := kubeFake(t, nil)
	k2.Opts.ProxyImage = "rolloutlab/rolloutlab:dev"
	ex.code = func(_ string, argv []string) int {
		if len(argv) > 1 && argv[1] == "ready" {
			return 1
		}
		return 0
	}
	l2, err := k2.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	in2, err := k2.StartReplica(ctx, l2, "api-new", 0)
	if err != nil {
		t.Fatal(err)
	}
	if in2.Proxy != nil || !strings.Contains(in2.ProxyError, "not ready") {
		t.Fatalf("instance %+v", in2)
	}
	if p, _ := cs2.CoreV1().Pods(l2.Network).Get(ctx, in2.ID, metav1.GetOptions{}); p.Labels[LabelAlias] != "api-new-0" || p.Labels[LabelService] != "api" {
		t.Fatalf("target names not restored: %v", p.Labels)
	}
	if _, err := cs2.CoreV1().Pods(l2.Network).Get(ctx, kubeProxyPodName(in2.ID), metav1.GetOptions{}); err == nil {
		t.Fatal("failed proxy pod left running")
	}
}

// RL-FR-13, RL-FR-35: a MySQL lab database gets its own data directory and the MySQL readiness
// probes; no PGDATA.
func TestKubeRuntimeMySQLDatabase(t *testing.T) {
	k, cs, ex := kubeFake(t, nil)
	ctx := context.Background()
	m := Manifest{APIVersion: ManifestVersion, LabID: "kube-mysql", Project: "p", LeaseSeconds: 600}
	m.Network.Internal = true
	c := ContainerDecl{Image: fakeDigest, ImageRef: "mysql:8.4", Role: "database", CPUs: 1, Tmpfs: []string{"/tmp"}}
	databaseDecl(&c, EngineMySQL)
	m.Containers = []ContainerDecl{c}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cs.CoreV1().Pods(l.Network).Get(ctx, l.ByRole("database").ID, metav1.GetOptions{})
	mounts := map[string]bool{}
	for _, vm := range p.Spec.Containers[0].VolumeMounts {
		mounts[vm.MountPath] = true
	}
	for _, e := range p.Spec.Containers[0].Env {
		if e.Name == "PGDATA" {
			t.Fatal("PGDATA set for MySQL")
		}
	}
	if !mounts["/var/lib/mysql"] || !mounts["/var/run/mysqld"] {
		t.Fatalf("mysql writable paths %v", mounts)
	}
	if !strings.Contains(strings.Join(ex.calls, "\n"), "mysqladmin") {
		t.Fatalf("mysql readiness not probed: %v", ex.calls)
	}
}

// RL-FR-35: lab pods request a small share of CPU and memory and are capped by their limits, like
// the Docker lab (limits only, no reservation): a lab must schedule on a node that can run its
// processes, not only on one with its summed limits free.
func TestKubePodsRequestBelowLimits(t *testing.T) {
	k, cs, _ := kubeFake(t, nil)
	ctx := context.Background()
	m := warehouseManifest(t)
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Containers {
		if c.Role != "service" && c.Role != "worker" {
			continue
		}
		if _, err := k.StartReplica(ctx, l, c.Name, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := k.StartReplica(ctx, l, c.Name, 1); err != nil {
			t.Fatal(err)
		}
	}
	pods, _ := cs.CoreV1().Pods(l.Network).List(ctx, metav1.ListOptions{})
	var cpu, mem int64
	for _, p := range pods.Items {
		r := p.Spec.Containers[0].Resources
		rc, lc := r.Requests.Cpu(), r.Limits.Cpu()
		rm, lm := r.Requests.Memory(), r.Limits.Memory()
		if rc.IsZero() || rm.IsZero() || lc.IsZero() || lm.IsZero() {
			t.Fatalf("%s: requests and limits must both be set: %+v", p.Name, r)
		}
		if rc.Cmp(*lc) >= 0 || rm.Cmp(*lm) > 0 {
			t.Fatalf("%s: requests %v/%v not below limits %v/%v", p.Name, rc, rm, lc, lm)
		}
		cpu += rc.MilliValue()
		mem += rm.Value()
	}
	if len(pods.Items) < 4 || cpu > 1000 || mem > 2<<30 {
		t.Fatalf("%d pods request %dm CPU and %d bytes: a small node cannot hold one lab", len(pods.Items), cpu, mem)
	}
}

// RL-FR-35: a pod the scheduler cannot place stays INCONCLUSIVE and the error names why (the
// scheduler's condition message and the container's waiting reason), so INFRA_ERROR is diagnosable.
func TestKubeRuntimeUnschedulableReason(t *testing.T) {
	k, _, _ := kubeFake(t, func(p *corev1.Pod) {
		if strings.HasPrefix(p.Name, "api-old-1") {
			p.Status.Phase = corev1.PodPending
			p.Status.PodIP = ""
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
				Reason: "Unschedulable", Message: "0/2 nodes are available: 1 Insufficient cpu."}}
		}
	})
	k.ReadyTimeout = 50 * time.Millisecond
	ctx := context.Background()
	m := warehouseManifest(t)
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.StartReplica(ctx, l, "api-old", 0); err != nil {
		t.Fatal(err)
	}
	_, err = k.StartReplica(ctx, l, "api-old", 1)
	if domain.CodeOf(err) != domain.CodeInconclusive || !strings.Contains(err.Error(), "Insufficient cpu") || !strings.Contains(err.Error(), "Unschedulable") {
		t.Fatalf("want INCONCLUSIVE naming the scheduler reason, got %v", err)
	}
	k2, _, _ := kubeFake(t, func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodPending
		p.Status.PodIP = ""
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "main", State: corev1.ContainerState{
			Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}}}
	})
	k2.ReadyTimeout = 50 * time.Millisecond
	if _, err := k2.Up(ctx, m); domain.CodeOf(err) != domain.CodeInconclusive || !strings.Contains(err.Error(), "ContainerCreating") {
		t.Fatalf("want INCONCLUSIVE naming the waiting reason, got %v", err)
	}
}

// RL-FR-35, RL-FR-16: the apache/kafka broker runs in the kube lab as its own user (fsGroup owns
// its memory volumes, the kube counterpart of the Docker lab's tmpfs owner), with the data VOLUMEs
// of the image, its configuration, log and native-codec dirs writable (the native dir at its own
// cap) and no RabbitMQ paths; readiness is the broker CLI with a small heap, by a fixed argv.
func TestKubeRuntimeKafkaBroker(t *testing.T) {
	k, cs, ex := kubeFake(t, nil)
	ctx := context.Background()
	m := Manifest{APIVersion: ManifestVersion, LabID: "kube-kafka", Project: "p", LeaseSeconds: 600}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: "kafka", Image: fakeDigest, ImageRef: "apache/kafka:3.9.0", Role: "broker", Engine: EngineKafka,
		Port: KafkaPort, MemoryMB: 1536, CPUs: 2, Env: kafkaEnv("kafka"), Tmpfs: append(append([]string{}, kafkaWritable...), kafkaNativeDir)}}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cs.CoreV1().Pods(l.Network).Get(ctx, l.ByRole("broker").ID, metav1.GetOptions{})
	sc := p.Spec.Containers[0].SecurityContext
	if sc.RunAsUser == nil || *sc.RunAsUser != 1000 || *sc.RunAsGroup != 1000 || p.Spec.SecurityContext.FSGroup == nil || *p.Spec.SecurityContext.FSGroup != 1000 {
		t.Fatalf("kafka must run as 1000:1000 with fsGroup 1000: %+v %+v", sc, p.Spec.SecurityContext)
	}
	vols := map[string]string{}
	for _, v := range p.Spec.Volumes {
		vols[v.Name] = v.EmptyDir.SizeLimit.String()
	}
	mounts := map[string]string{}
	for _, vm := range p.Spec.Containers[0].VolumeMounts {
		mounts[vm.MountPath] = vols[vm.Name]
	}
	for _, want := range []string{"/var/lib/kafka/data", "/opt/kafka/config", "/opt/kafka/logs", "/tmp"} {
		if _, ok := mounts[want]; !ok {
			t.Fatalf("kafka writable paths %v miss %s", mounts, want)
		}
	}
	if mounts[kafkaNativeDir] != fmt.Sprintf("%dMi", kafkaNativeMB) {
		t.Fatalf("native codec dir %q, want %dMi", mounts[kafkaNativeDir], kafkaNativeMB)
	}
	if _, ok := mounts["/var/lib/rabbitmq"]; ok {
		t.Fatalf("kafka gets RabbitMQ paths: %v", mounts)
	}
	probe := strings.Join(ex.calls, "\n")
	if !strings.Contains(probe, "env KAFKA_HEAP_OPTS=-Xmx128m -Xms32m /opt/kafka/bin/kafka-broker-api-versions.sh --bootstrap-server localhost:9092") {
		t.Fatalf("kafka readiness: %v", ex.calls)
	}
}

// RL-FR-35, RL-FR-17: Memcached runs in the kube lab without Redis paths and, like the Docker
// lab, is ready once running (the image ships no client; the lab's client retries its dial).
func TestKubeRuntimeMemcached(t *testing.T) {
	k, cs, ex := kubeFake(t, nil)
	ctx := context.Background()
	m := Manifest{APIVersion: ManifestVersion, LabID: "kube-memcached", Project: "p", LeaseSeconds: 600}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: "memcached", Image: fakeDigest, ImageRef: "memcached:1.6", Role: "cache", Engine: EngineMemcached, Port: MemcachedPort}}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cs.CoreV1().Pods(l.Network).Get(ctx, l.ByRole("cache").ID, metav1.GetOptions{})
	for _, vm := range p.Spec.Containers[0].VolumeMounts {
		if vm.MountPath == "/data" {
			t.Fatal("memcached gets the Redis data path")
		}
	}
	if len(ex.calls) != 0 {
		t.Fatalf("memcached probed by exec: %v", ex.calls)
	}
	if l.ByRole("cache").Host == "" {
		t.Fatal("memcached has no address")
	}
}

// RL-FR-35, RL-FR-11: the Kubernetes API cannot read image configuration, so the kube lab takes an
// application image's VOLUME paths from its release pin: each becomes a size-capped writable
// directory like on the Docker lab, content the image ships there is reported UNKNOWN (the empty
// directory hides it), and an image whose volumes were not recorded is reported UNKNOWN (its VOLUME
// paths stay read-only). Infrastructure keeps its known data directories.
func TestKubeImageVolumesFromPin(t *testing.T) {
	k, cs, _ := kubeFake(t, nil)
	ctx := context.Background()
	m := warehouseManifest(t)
	for i := range m.Containers {
		if m.Containers[i].Name == "api-new" {
			m.Containers[i].ImageVolumes = []releases.PinnedVolume{{Path: "/srv/data", ShipsContent: true}, {Path: "/var/cache/app"}}
			m.Containers[i].ImageVolumesPinned = true
		}
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	l, err := k.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range NotesOf(l) {
		if strings.Contains(n, "postgres") {
			t.Fatalf("infrastructure with known data directories noted: %s", n)
		}
	}
	in, err := k.StartReplica(ctx, l, "api-new", 0)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cs.CoreV1().Pods(l.Network).Get(ctx, in.ID, metav1.GetOptions{})
	mounts := map[string]string{}
	for _, vm := range p.Spec.Containers[0].VolumeMounts {
		mounts[vm.MountPath] = vm.Name
	}
	limits := map[string]string{}
	for _, v := range p.Spec.Volumes {
		if v.EmptyDir == nil || v.EmptyDir.Medium != corev1.StorageMediumMemory || v.EmptyDir.SizeLimit == nil {
			t.Fatalf("volume %s is not a capped memory emptyDir", v.Name)
		}
		limits[v.Name] = v.EmptyDir.SizeLimit.String()
	}
	c, _ := l.Decl("api-new")
	want := writablePaths(c, []string{"/srv/data", "/var/cache/app"})
	for path, mb := range want {
		if limits[mounts[path]] != fmt.Sprintf("%dMi", mb) {
			t.Fatalf("%s: mount %q limit %q, want %d Mi (mounts %v)", path, mounts[path], limits[mounts[path]], mb, mounts)
		}
	}
	notes := strings.Join(NotesOf(l), "\n")
	if !strings.Contains(notes, UnknownNotePrefix+"image of api-new ships content under VOLUME /srv/data") || strings.Contains(notes, "VOLUME /var/cache/app") {
		t.Fatalf("notes:\n%s", notes)
	}
	if strings.Contains(notes, "api-new are not recorded") {
		t.Fatalf("pinned volumes reported unrecorded:\n%s", notes)
	}
	if _, err := k.StartReplica(ctx, l, "api-old", 0); err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(NotesOf(l), "\n"); !strings.Contains(notes, UnknownNotePrefix+"image VOLUME paths of api-old are not recorded in its release pin") {
		t.Fatalf("unrecorded volumes not reported:\n%s", notes)
	}
	// The rendered objects carry the same writable paths.
	objs, err := KubeObjects(m, map[string]int{"api-new": 1})
	if err != nil {
		t.Fatal(err)
	}
	y, _ := KubeYAML(objs)
	for _, path := range []string{"/srv/data", "/var/cache/app"} {
		if !strings.Contains(string(y), "mountPath: "+path) {
			t.Fatalf("rendered objects miss %s", path)
		}
	}
	// A manifest with an unclean VOLUME path is refused.
	bad := m
	bad.Containers = append([]ContainerDecl(nil), m.Containers...)
	for i := range bad.Containers {
		if bad.Containers[i].Name == "api-new" {
			bad.Containers[i].ImageVolumes = []releases.PinnedVolume{{Path: "/srv/../etc"}}
		}
	}
	if err := bad.Validate(); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("unclean VOLUME path: %v", err)
	}
}
