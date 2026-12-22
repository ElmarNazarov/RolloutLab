package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab/proxy"
)

// PodExecutor runs a fixed argv in a container of a lab pod; it never runs shell text.
type PodExecutor interface {
	Exec(ctx context.Context, namespace, pod, container string, argv []string, stdin []byte) (*ExecResult, error)
}

// KubeRuntime implements Runtime on a Kubernetes cluster (RL-FR-35). Every lab is a namespace of
// its own ("rl-" + hash of the lab ID) with restricted Pod Security enforced, a default-deny
// network policy, a lab-network policy that only connects the lab's own pods (and the worker),
// a quota, and pods and headless services rendered by kubePod and kubeService. The runtime only
// ever creates, changes or deletes objects inside namespaces it created (prefix "rl-" and the lab
// label); it has no deploy path.
type KubeRuntime struct {
	Client   kubernetes.Interface
	Executor PodExecutor
	Opts     KubeOptions
	// ReadyTimeout bounds the wait for a pod to run and for infrastructure to answer (default 3 min);
	// PollInterval is the status poll period (default 500 ms).
	ReadyTimeout time.Duration
	PollInterval time.Duration
}

// LabModeKube selects the Kubernetes lab (ROLLOUTLAB_LAB_MODE=kube, Helm worker.labMode: kube).
const LabModeKube = "kube"

// KubeOptionsFromEnv reads the worker's Kubernetes lab settings: ROLLOUTLAB_KUBE_WORKER_NAMESPACE
// (default: the pod's namespace file), ROLLOUTLAB_KUBE_WORKER_LABELS ("k=v,..."; default
// app.kubernetes.io/name=rolloutlab-worker), ROLLOUTLAB_KUBE_IMAGE_USERS (ParseImageUsers) and
// ROLLOUTLAB_KUBE_PULL_POLICY (Never|IfNotPresent).
func KubeOptionsFromEnv(getenv func(string) string) (KubeOptions, error) {
	o := KubeOptions{WorkerNamespace: getenv("ROLLOUTLAB_KUBE_WORKER_NAMESPACE"),
		WorkerLabels: map[string]string{"app.kubernetes.io/name": "rolloutlab-worker"},
		RunnerRole:   getenv("ROLLOUTLAB_KUBE_RUNNER_ROLE"), RunnerServiceAccount: getenv("ROLLOUTLAB_KUBE_RUNNER_SERVICE_ACCOUNT"),
		ProxyImage: getenv("ROLLOUTLAB_KUBE_PROXY_IMAGE"), ProxyCommand: getenv("ROLLOUTLAB_KUBE_PROXY_COMMAND")}
	if o.ProxyCommand != "" && !strings.HasPrefix(o.ProxyCommand, "/") {
		return o, domain.E(domain.CodeInvalidInput, "ROLLOUTLAB_KUBE_PROXY_COMMAND %q: want an absolute path", o.ProxyCommand)
	}
	if o.WorkerNamespace == "" {
		if b, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
			o.WorkerNamespace = strings.TrimSpace(string(b))
		}
	}
	var err error
	if s := getenv("ROLLOUTLAB_KUBE_WORKER_LABELS"); s != "" {
		if o.WorkerLabels, err = parseLabels("ROLLOUTLAB_KUBE_WORKER_LABELS", s); err != nil {
			return o, err
		}
	}
	if o.NodeSelector, err = parseLabels("ROLLOUTLAB_KUBE_NODE_SELECTOR", getenv("ROLLOUTLAB_KUBE_NODE_SELECTOR")); err != nil {
		return o, err
	}
	if o.Tolerations, err = ParseTolerations(getenv("ROLLOUTLAB_KUBE_NODE_TOLERATIONS")); err != nil {
		return o, err
	}
	switch v := getenv("ROLLOUTLAB_KUBE_REQUIRE_DEDICATED_NODES"); v {
	case "", "0", "false":
	case "1", "true":
		o.RequireDedicatedNodes = true
		if len(o.NodeSelector) == 0 || len(o.Tolerations) == 0 {
			return o, domain.E(domain.CodeInvalidInput, "ROLLOUTLAB_KUBE_REQUIRE_DEDICATED_NODES needs ROLLOUTLAB_KUBE_NODE_SELECTOR and ROLLOUTLAB_KUBE_NODE_TOLERATIONS")
		}
	default:
		return o, domain.E(domain.CodeInvalidInput, "ROLLOUTLAB_KUBE_REQUIRE_DEDICATED_NODES %q: want true or false", v)
	}
	if o.RunnerRole != "" {
		ns, name, ok := strings.Cut(o.RunnerServiceAccount, "/")
		if !ok || !dnsLabelOK.MatchString(ns) || !dnsLabelOK.MatchString(name) {
			return o, domain.E(domain.CodeInvalidInput, "ROLLOUTLAB_KUBE_RUNNER_SERVICE_ACCOUNT %q: want namespace/name", o.RunnerServiceAccount)
		}
	}
	users, err := ParseImageUsers(getenv("ROLLOUTLAB_KUBE_IMAGE_USERS"))
	if err != nil {
		return o, err
	}
	o.ImageUsers = users
	switch p := getenv("ROLLOUTLAB_KUBE_PULL_POLICY"); p {
	case "", "Never", "IfNotPresent":
		o.PullPolicy = p
	default:
		return o, domain.E(domain.CodeInvalidInput, "ROLLOUTLAB_KUBE_PULL_POLICY %q: want Never or IfNotPresent", p)
	}
	return o, nil
}

// parseLabels parses "k=v,k=v" (empty: nil).
func parseLabels(name, s string) (map[string]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok || k == "" || !kubeLabelOK.MatchString(v) {
			return nil, domain.E(domain.CodeInvalidInput, "%s: %q is not key=value", name, kv)
		}
		out[k] = v
	}
	return out, nil
}

func (k *KubeRuntime) Name() string { return "kube" }

func (k *KubeRuntime) readyTimeout() time.Duration {
	if k.ReadyTimeout > 0 {
		return k.ReadyTimeout
	}
	return 3 * time.Minute
}

func (k *KubeRuntime) poll() time.Duration {
	if k.PollInterval > 0 {
		return k.PollInterval
	}
	return 500 * time.Millisecond
}

func (k *KubeRuntime) sleep(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(k.poll()):
		return nil
	}
}

var digestRef = regexp.MustCompile(`@sha256:[0-9a-f]{64}$|^sha256:[0-9a-f]{64}$`)

// digestImage reports whether an image names content by digest (a bare image ID or a reference
// with @sha256:), which is all the lab ever runs.
func digestImage(img string) bool {
	return digestRef.MatchString(img)
}

// create converts a rendered object to its typed form and creates it.
func (k *KubeRuntime) create(ctx context.Context, o obj) (metav1.Object, error) {
	return k.createOpts(ctx, o, metav1.CreateOptions{})
}

// createWith creates with explicit options (server-side dry run in admission tests).
func (k *KubeRuntime) createWith(ctx context.Context, o obj, opts metav1.CreateOptions) error {
	_, err := k.createOpts(ctx, o, opts)
	return err
}

func (k *KubeRuntime) createOpts(ctx context.Context, o obj, opts metav1.CreateOptions) (metav1.Object, error) {
	b, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	md, _ := o["metadata"].(obj)
	ns, _ := md["namespace"].(string)
	if o["kind"] != "Namespace" && !strings.HasPrefix(ns, "rl-") {
		return nil, domain.E(domain.CodePolicyDenied, "refusing to create %v outside a lab namespace (%q)", o["kind"], ns)
	}
	switch o["kind"] {
	case "Namespace":
		var x corev1.Namespace
		if err := json.Unmarshal(b, &x); err != nil {
			return nil, err
		}
		return k.Client.CoreV1().Namespaces().Create(ctx, &x, opts)
	case "NetworkPolicy":
		var x networkingv1.NetworkPolicy
		if err := json.Unmarshal(b, &x); err != nil {
			return nil, err
		}
		return k.Client.NetworkingV1().NetworkPolicies(ns).Create(ctx, &x, opts)
	case "ResourceQuota":
		var x corev1.ResourceQuota
		if err := json.Unmarshal(b, &x); err != nil {
			return nil, err
		}
		return k.Client.CoreV1().ResourceQuotas(ns).Create(ctx, &x, opts)
	case "Service":
		var x corev1.Service
		if err := json.Unmarshal(b, &x); err != nil {
			return nil, err
		}
		return k.Client.CoreV1().Services(ns).Create(ctx, &x, opts)
	case "Pod":
		var x corev1.Pod
		if err := json.Unmarshal(b, &x); err != nil {
			return nil, err
		}
		return k.Client.CoreV1().Pods(ns).Create(ctx, &x, opts)
	case "RoleBinding":
		var x rbacv1.RoleBinding
		if err := json.Unmarshal(b, &x); err != nil {
			return nil, err
		}
		return k.Client.RbacV1().RoleBindings(ns).Create(ctx, &x, opts)
	}
	return nil, domain.E(domain.CodeInternal, "unsupported lab object kind %v", o["kind"])
}

// createLab creates an object inside a new lab namespace. Right after the namespace's RoleBinding
// the authorizer may still deny the worker for a moment; Forbidden is retried briefly.
func (k *KubeRuntime) createLab(ctx context.Context, o obj) (metav1.Object, error) {
	deadline := time.Now().Add(15 * time.Second)
	for {
		x, err := k.create(ctx, o)
		if err == nil || !apierrors.IsForbidden(err) || k.Opts.RunnerRole == "" || o["kind"] == "Namespace" || o["kind"] == "RoleBinding" || time.Now().After(deadline) {
			return x, err
		}
		if err := k.sleep(ctx); err != nil {
			return nil, err
		}
	}
}

func (k *KubeRuntime) Up(ctx context.Context, m Manifest) (*Lab, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	for _, c := range m.Containers {
		if !digestImage(c.Image) {
			return nil, domain.E(domain.CodeInvalidInput, "image for %s is not pinned to a digest", c.Name)
		}
	}
	lease := m.LeaseSeconds
	if lease == 0 {
		lease = 3600
	}
	ns := KubeNamespace(m.LabID)
	l := &Lab{ID: m.LabID, Project: m.Project, Network: ns, Manifest: m, Instances: map[string]*Instance{},
		LeaseEnd: domain.Now().Add(time.Duration(lease) * time.Second)}
	if needsProxy(m) {
		// Without a proxy image the lab still runs; delay faults on its targets are then
		// UNSUPPORTED with this reason (RL-FR-19).
		if k.Opts.ProxyImage == "" {
			l.ProxyUnavailable = "no delay proxy image configured for the kube lab (ROLLOUTLAB_KUBE_PROXY_IMAGE)"
		} else {
			l.ProxyImage = k.Opts.ProxyImage
		}
	}
	// A profile that requires dedicated sandbox nodes refuses before anything is created.
	if err := k.checkDedicatedNodes(ctx); err != nil {
		return nil, err
	}
	// Leftovers of an earlier lab with this ID are removed only once their lease expired; a live
	// lease means another attempt may own the lab (RL-NFR-10, RL-FR-34).
	if err := k.clearStale(ctx, m.LabID, ns); err != nil {
		return nil, err
	}
	fail := func(err error) (*Lab, error) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		_ = k.Down(cctx, l)
		return nil, err
	}
	for i, o := range kubeLabObjects(m, k.Opts, l.LeaseEnd.Unix()) {
		created, err := k.createLab(ctx, o)
		if err != nil {
			if i == 0 {
				return nil, domain.Wrap(domain.CodeInternal, err, "create lab namespace %s", ns)
			}
			return fail(domain.Wrap(domain.CodeInternal, err, "create lab %v", o["kind"]))
		}
		if i == 0 {
			l.NetworkID = string(created.GetUID())
		}
	}
	// Infrastructure first, then out-of-scope services at their fixed version; services under
	// test are started on demand by the executor.
	for _, fixed := range []bool{false, true} {
		for _, c := range m.Containers {
			if isFixed(c) != fixed || (!fixed && onDemand(c)) {
				continue
			}
			in, err := k.start(ctx, l, c, 0)
			if err != nil {
				return fail(err)
			}
			if err := k.waitReady(ctx, l, in, c); err != nil {
				return fail(err)
			}
		}
	}
	return l, nil
}

// start creates the pod and the services of one container and waits until it runs with an IP. A
// LatencyProxy container starts behind a delay proxy pod that holds its in-lab names (RL-FR-19); a
// proxy that cannot start leaves the pod unproxied with its names and the reason recorded.
func (k *KubeRuntime) start(ctx context.Context, l *Lab, c ContainerDecl, index int) (*Instance, error) {
	aliases := kubeAliases(c, index)
	alias := ""
	if (c.Role == "service" || c.Role == "worker") && !isFixed(c) {
		alias = aliases[0].Name
	}
	proxied := c.LatencyProxy && l.ProxyImage != ""
	pod := kubePod(l.Manifest, c, index, alias, k.Opts, proxied)
	name := pod["metadata"].(obj)["name"].(string)
	if _, err := k.create(ctx, pod); err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "create pod %s", name)
	}
	ip, err := k.waitRunning(ctx, l, name)
	if err != nil {
		k.deletePod(context.WithoutCancel(ctx), l.Network, name, 0)
		return nil, err
	}
	var px *Instance
	var pxErr string
	switch {
	case c.LatencyProxy && !proxied:
		pxErr = "no proxy image: " + l.ProxyUnavailable
	case proxied:
		if px, err = k.startProxy(ctx, l, c, name, ip, alias); err != nil {
			pxErr = err.Error()
			// The pod takes its names back, so peers still reach it (unproxied).
			if perr := k.patchLabels(ctx, l, name, kubeNameLabels(c, alias)); perr != nil {
				k.deletePod(context.WithoutCancel(ctx), l.Network, name, 0)
				return nil, domain.Wrap(domain.CodeInternal, perr, "restore names of %s", name)
			}
		}
	}
	k.noteImageVolumes(l, c)
	names := make([]string, 0, len(aliases))
	for _, a := range aliases {
		names = append(names, a.Name)
		if a.Service != a.Name {
			l.addNote(fmt.Sprintf(UnknownNotePrefix+"in-lab name %s of %s is not a valid Kubernetes service name (served as %s): peers addressing %s do not resolve it in the kube lab", a.Name, c.Name, a.Service, a.Name))
		}
		if _, err := k.create(ctx, kubeService(l.Manifest, a, c.Port)); err != nil && !apierrors.IsAlreadyExists(err) {
			k.deletePod(context.WithoutCancel(ctx), l.Network, name, 0)
			if px != nil {
				k.deletePod(context.WithoutCancel(ctx), l.Network, px.ID, 0)
			}
			return nil, domain.Wrap(domain.CodeInternal, err, "create service %s", a.Service)
		}
	}
	// The worker addresses pods by IP: unique across labs, no shared alias is ambiguous.
	in := &Instance{Name: name, ID: name, Role: c.Role, Service: c.Service, Version: c.Version, Index: index, Alias: aliases[0].Name, Port: c.Port,
		Aliases: names, Engine: c.Engine, Host: ip, Proxy: px, ProxyError: pxErr}
	l.mu.Lock()
	l.Instances[name] = in
	l.mu.Unlock()
	return in, nil
}

// noteImageVolumes reports what the kube lab cannot reproduce about an image's VOLUMEs (RL-FR-11,
// RL-FR-35): content the image ships under a recorded VOLUME is hidden by the empty directory the lab
// mounts there, and an application image whose VOLUMEs were not recorded with its pin keeps those
// paths read-only (the Kubernetes API cannot read image configuration).
func (k *KubeRuntime) noteImageVolumes(l *Lab, c ContainerDecl) {
	if !c.ImageVolumesPinned {
		if !infraRole(c.Role) {
			l.addNote(fmt.Sprintf(UnknownNotePrefix+"image VOLUME paths of %s are not recorded in its release pin (re-run rolloutlab release pin); the kube lab cannot read image configuration, so they stay read-only unless declared writable", c.Name))
		}
		return
	}
	for _, v := range c.ImageVolumes {
		if v.ShipsContent {
			l.addNote(fmt.Sprintf(UnknownNotePrefix+"image of %s ships content under VOLUME %s; the lab mounts an empty size-capped directory there, so that content is absent in the lab", c.Name, v.Path))
		}
	}
}

// startProxy starts the delay proxy pod in front of target and waits until it listens. On failure
// nothing is left running.
func (k *KubeRuntime) startProxy(ctx context.Context, l *Lab, c ContainerDecl, target, targetIP, alias string) (*Instance, error) {
	pod := kubeProxyPod(l.Manifest, c, target, targetIP, alias, k.Opts)
	name := pod["metadata"].(obj)["name"].(string)
	if _, err := k.create(ctx, pod); err != nil {
		return nil, err
	}
	fail := func(err error) (*Instance, error) {
		k.deletePod(context.WithoutCancel(ctx), l.Network, name, 0)
		return nil, err
	}
	ip, err := k.waitRunning(ctx, l, name)
	if err != nil {
		return fail(err)
	}
	px := &Instance{Name: name, ID: name, Role: RoleProxy, Service: c.Service, Version: c.Version, Host: ip, Port: c.Port}
	argv := []string{k.Opts.proxyCommand(), "ready"}
	for _, p := range proxyPorts(c) {
		argv = append(argv, "-port", strconv.Itoa(p))
	}
	deadline := time.Now().Add(proxyReadyTimeout)
	for {
		r, err := k.Exec(ctx, l, px, argv, nil)
		if err == nil && r.ExitCode == 0 {
			return px, nil
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = fmt.Errorf("exit %d: %s", r.ExitCode, tail(string(r.Stderr), 200))
			}
			return fail(fmt.Errorf("delay proxy %s not ready within %s: %v", name, proxyReadyTimeout, err))
		}
		if err := k.sleep(ctx); err != nil {
			return fail(err)
		}
	}
}

func (k *KubeRuntime) patchLabels(ctx context.Context, l *Lab, pod string, labels obj) error {
	b, err := json.Marshal(obj{"metadata": obj{"labels": labels}})
	if err != nil {
		return err
	}
	_, err = k.Client.CoreV1().Pods(l.Network).Patch(ctx, pod, types.MergePatchType, b, metav1.PatchOptions{})
	return err
}

// SetLatency sets the latency the delay proxy pod in front of in adds per direction (0, 0 removes
// it). An instance without a proxy is UNSUPPORTED with the reason (RL-FR-19).
func (k *KubeRuntime) SetLatency(ctx context.Context, l *Lab, in *Instance, latencyMs, jitterMs int) error {
	if latencyMs < 0 || latencyMs > proxy.MaxMs || jitterMs < 0 || jitterMs > proxy.MaxMs {
		return domain.E(domain.CodeInvalidInput, "latency %d ms / jitter %d ms outside [0, %d]", latencyMs, jitterMs, proxy.MaxMs)
	}
	if in.Proxy == nil {
		return domain.E(domain.CodeUnsupported, "%s", proxyAbsence(l, in))
	}
	r, err := k.Exec(ctx, l, in.Proxy, []string{k.Opts.proxyCommand(), "set", "-latency-ms", strconv.Itoa(latencyMs), "-jitter-ms", strconv.Itoa(jitterMs)}, nil)
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return domain.E(domain.CodeInternal, "set latency on %s: exit %d: %s", in.Proxy.Name, r.ExitCode, tail(string(r.Stderr), 200))
	}
	return nil
}

// podStartFailure names container states that never recover by waiting.
var podStartFailure = map[string]bool{"ErrImageNeverPull": true, "ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true,
	"CreateContainerConfigError": true, "CreateContainerError": true, "RunContainerError": true, "CrashLoopBackOff": true}

func (k *KubeRuntime) waitRunning(ctx context.Context, l *Lab, name string) (string, error) {
	deadline := time.Now().Add(k.readyTimeout())
	for {
		p, err := k.Client.CoreV1().Pods(l.Network).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return "", domain.Wrap(domain.CodeInternal, err, "read pod %s", name)
		}
		if err := podFailed(p); err != nil {
			return "", domain.E(domain.CodeInternal, "%s: %v%s", name, err, k.logTail(ctx, l.Network, name))
		}
		if p.Status.Phase == corev1.PodRunning && p.Status.PodIP != "" {
			if err := k.checkPlacement(ctx, p); err != nil {
				return "", err
			}
			return p.Status.PodIP, nil
		}
		if time.Now().After(deadline) {
			return "", domain.E(domain.CodeInconclusive, "%s not running within %s (phase %s%s)", name, k.readyTimeout(), p.Status.Phase, podPendingReason(p))
		}
		if err := k.sleep(ctx); err != nil {
			return "", err
		}
	}
}

// podPendingReason names why a pod is not running yet: the scheduler's condition (an unschedulable
// pod names the missing node resources) and the container's waiting reason (RL-FR-35).
func podPendingReason(p *corev1.Pod) string {
	var parts []string
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status != corev1.ConditionTrue && (c.Reason != "" || c.Message != "") {
			parts = append(parts, strings.TrimSpace(c.Reason+": "+c.Message))
		}
	}
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" {
			parts = append(parts, strings.TrimSpace(w.Reason+" "+w.Message))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "; " + strings.Join(parts, "; ")
}

// podFailed reports a pod that ended or cannot start; Pod Security refusals surface as create errors.
func podFailed(p *corev1.Pod) error {
	switch p.Status.Phase {
	case corev1.PodFailed, corev1.PodSucceeded:
		code := int32(-1)
		for _, cs := range p.Status.ContainerStatuses {
			if t := cs.State.Terminated; t != nil {
				code = t.ExitCode
			}
		}
		return fmt.Errorf("pod %s (exit %d)", p.Status.Phase, code)
	}
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && podStartFailure[w.Reason] {
			return fmt.Errorf("%s: %s", w.Reason, w.Message)
		}
		if t := cs.State.Terminated; t != nil {
			return fmt.Errorf("container exited (%d): %s", t.ExitCode, t.Reason)
		}
	}
	return nil
}

func (k *KubeRuntime) logTail(ctx context.Context, ns, pod string) string {
	s, err := k.podLogs(ctx, ns, pod, 30)
	if err != nil || s == "" {
		return ""
	}
	return ": " + tail(s, 600)
}

// waitReady waits until infrastructure answers (same probes as the Docker lab, fixed argv).
func (k *KubeRuntime) waitReady(ctx context.Context, l *Lab, in *Instance, c ContainerDecl) error {
	var probes [][]string
	switch {
	case c.Role == "database":
		// Fixed argv per engine; the server must answer a real query (RL-FR-11, RL-FR-13).
		probes = databaseReady(c.Engine)
	default:
		probes = engineReady(c.Engine)
	}
	if len(probes) == 0 {
		return nil
	}
	deadline := time.Now().Add(k.readyTimeout())
	for {
		p, err := k.Client.CoreV1().Pods(l.Network).Get(ctx, in.ID, metav1.GetOptions{})
		if err != nil {
			return domain.Wrap(domain.CodeInternal, err, "read pod %s", in.ID)
		}
		if err := podFailed(p); err != nil {
			return domain.E(domain.CodeInternal, "%s: %v%s", in.Name, err, k.logTail(ctx, l.Network, in.ID))
		}
		ok := true
		for _, argv := range probes {
			if env := engineExecEnv(c.Engine); len(env) > 0 {
				// Pod exec carries no environment: the fixed variables go through env(1), still
				// one fixed argv and no shell (RL-FR-16).
				argv = append(append([]string{"env"}, env...), argv...)
			}
			if r, err := k.Exec(ctx, l, in, argv, nil); err != nil || r.ExitCode != 0 {
				ok = false
				break
			}
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return domain.E(domain.CodeInconclusive, "%s not ready within %s", in.Name, k.readyTimeout())
		}
		if err := k.sleep(ctx); err != nil {
			return err
		}
	}
}

func (k *KubeRuntime) StartReplica(ctx context.Context, l *Lab, decl string, index int) (*Instance, error) {
	c, ok := l.Decl(decl)
	if !ok {
		return nil, domain.E(domain.CodeInvalidInput, "no container %s in manifest", decl)
	}
	return k.start(ctx, l, c, index)
}

func (k *KubeRuntime) deletePod(ctx context.Context, ns, name string, grace int64) {
	_ = k.Client.CoreV1().Pods(ns).Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: &grace})
}

// remove deletes a pod and waits until it is gone, so a replaced replica never serves again.
func (k *KubeRuntime) remove(ctx context.Context, l *Lab, in *Instance, grace int64) error {
	err := k.Client.CoreV1().Pods(l.Network).Delete(ctx, in.ID, metav1.DeleteOptions{GracePeriodSeconds: &grace})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	deadline := time.Now().Add(time.Duration(grace)*time.Second + 60*time.Second)
	for {
		_, err := k.Client.CoreV1().Pods(l.Network).Get(ctx, in.ID, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			break
		}
		if time.Now().After(deadline) {
			return domain.E(domain.CodeInternal, "pod %s still present after delete", in.ID)
		}
		if err := k.sleep(ctx); err != nil {
			return err
		}
	}
	if in.Proxy != nil {
		if err := k.Client.CoreV1().Pods(l.Network).Delete(ctx, in.Proxy.ID, metav1.DeleteOptions{GracePeriodSeconds: &grace}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	l.mu.Lock()
	delete(l.Instances, in.Name)
	l.mu.Unlock()
	return nil
}

func (k *KubeRuntime) StopReplica(ctx context.Context, l *Lab, in *Instance) error {
	return k.remove(ctx, l, in, 10)
}

func (k *KubeRuntime) Kill(ctx context.Context, l *Lab, in *Instance) error {
	return k.remove(ctx, l, in, 0)
}

func (k *KubeRuntime) Exec(ctx context.Context, l *Lab, in *Instance, argv []string, stdin []byte) (*ExecResult, error) {
	if k.Executor == nil {
		return nil, domain.E(domain.CodeInternal, "kube lab has no pod executor")
	}
	if !strings.HasPrefix(l.Network, "rl-") {
		return nil, domain.E(domain.CodePolicyDenied, "refusing exec outside a lab namespace")
	}
	// A pod on a node that stops reporting never answers: the exec stream would hang until TCP gives
	// up. The exec is watched and ended as an infrastructure error once the pod or its node is lost
	// (RL-T-29).
	ectx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go k.watchExec(ectx, cancel, l.Network, in.ID)
	r, err := k.Executor.Exec(ectx, l.Network, in.ID, "main", argv, stdin)
	if cause := context.Cause(ectx); err != nil && ctx.Err() == nil && cause != nil && !errors.Is(cause, context.Canceled) {
		return nil, cause
	}
	return r, err
}

// execWatchInterval is how often a running exec checks that its pod and the pod's node are alive.
var execWatchInterval = 5 * time.Second

// watchExec cancels an exec when its pod is gone, stopped running or its node is not Ready.
func (k *KubeRuntime) watchExec(ctx context.Context, cancel context.CancelCauseFunc, ns, pod string) {
	t := time.NewTicker(execWatchInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		p, err := k.Client.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			cancel(domain.E(domain.CodeInconclusive, "lab pod %s lost during exec (pod gone)", pod))
			return
		case err != nil:
			continue
		case p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning:
			cancel(domain.E(domain.CodeInconclusive, "lab pod %s lost during exec (phase %s%s)", pod, p.Status.Phase, statusReason(p)))
			return
		case p.Spec.NodeName == "":
			continue
		}
		n, err := k.Client.CoreV1().Nodes().Get(ctx, p.Spec.NodeName, metav1.GetOptions{})
		if err == nil && !nodeHealthy(n) {
			cancel(domain.E(domain.CodeInconclusive, "lab pod %s lost during exec (node %s not Ready)", pod, n.Name))
			return
		}
	}
}

func (k *KubeRuntime) podLogs(ctx context.Context, ns, pod string, lines int64) (string, error) {
	b, err := k.Client.CoreV1().Pods(ns).GetLogs(pod, &corev1.PodLogOptions{Container: "main", TailLines: &lines}).DoRaw(ctx)
	return string(b), err
}

func (k *KubeRuntime) Logs(ctx context.Context, l *Lab, in *Instance) (string, error) {
	return k.podLogs(ctx, l.Network, in.ID, 200)
}

// setNet flips the lab-network label of an instance and of its delay proxy, so a proxied instance
// is cut together with its proxy and peers time out instead of being refused.
func (k *KubeRuntime) setNet(ctx context.Context, l *Lab, in *Instance, v string) error {
	if in.Proxy != nil {
		if err := k.patchLabels(ctx, l, in.Proxy.ID, obj{LabelNet: v}); err != nil {
			return err
		}
	}
	return k.patchLabels(ctx, l, in.ID, obj{LabelNet: v})
}

// Partition removes the instance from the lab network: without LabelNet=on only the default-deny
// policy selects it, so peers' requests time out (RL-FR-19).
func (k *KubeRuntime) Partition(ctx context.Context, l *Lab, in *Instance) error {
	return k.setNet(ctx, l, in, "off")
}

// Heal reconnects a partitioned instance; its services select it by labels that never changed.
func (k *KubeRuntime) Heal(ctx context.Context, l *Lab, in *Instance) error {
	return k.setNet(ctx, l, in, "on")
}

// StallsThroughProxy: the Kubernetes API cannot pause a pod, so the kube lab stalls a target in its
// delay proxy pod instead (mode stall holds every forwarded chunk, both directions, new connections
// included). Unlike a pause, the target's own processes keep running and its outbound traffic is
// not held; peers reaching it through its in-lab names hang as with a pause (RL-FR-19, RL-FR-35).
func (k *KubeRuntime) StallsThroughProxy() bool { return true }

// Freeze stalls the target in its delay proxy pod. A target without a proxy (no stall or delay fault
// declared for it, no proxy image, or a proxy that never listened) is UNSUPPORTED with the reason,
// never silently skipped (RL-FR-19).
func (k *KubeRuntime) Freeze(ctx context.Context, l *Lab, in *Instance) error {
	return k.setMode(ctx, l, in, proxy.ModeStall)
}

// Thaw releases a stalled target: its proxy forwards again and delivers the held chunks in order.
func (k *KubeRuntime) Thaw(ctx context.Context, l *Lab, in *Instance) error {
	return k.setMode(ctx, l, in, proxy.ModeForward)
}

func (k *KubeRuntime) setMode(ctx context.Context, l *Lab, in *Instance, mode string) error {
	if in.Proxy == nil {
		return domain.E(domain.CodeUnsupported, "the kube lab stalls a pod in its delay proxy (the Kubernetes API has no pause): %s", proxyAbsence(l, in))
	}
	r, err := k.Exec(ctx, l, in.Proxy, []string{k.Opts.proxyCommand(), "mode", mode}, nil)
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return domain.E(domain.CodeInternal, "set mode %s on %s: exit %d: %s", mode, in.Proxy.Name, r.ExitCode, tail(string(r.Stderr), 200))
	}
	return nil
}

// Down deletes the lab namespace; Kubernetes removes everything in it.
func (k *KubeRuntime) Down(ctx context.Context, l *Lab) error {
	ns := l.Network
	if ns == "" {
		ns = KubeNamespace(l.ID)
	}
	if !strings.HasPrefix(ns, "rl-") {
		return domain.E(domain.CodePolicyDenied, "refusing to delete namespace %q: not a lab namespace", ns)
	}
	bg := metav1.DeletePropagationBackground
	err := k.Client.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{PropagationPolicy: &bg})
	if err != nil && !apierrors.IsNotFound(err) {
		return domain.Wrap(domain.CodeInternal, err, "lab cleanup")
	}
	return nil
}

// labNamespace reports whether a namespace is one this runtime created.
func labNamespace(ns *corev1.Namespace) bool {
	_, ok := ns.Labels[LabelLab]
	return ok && strings.HasPrefix(ns.Name, "rl-")
}

func (k *KubeRuntime) clearStale(ctx context.Context, labID, ns string) error {
	cur, err := k.Client.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return domain.Wrap(domain.CodeInternal, err, "read namespace of lab %s", labID)
	}
	if !labNamespace(cur) {
		return domain.E(domain.CodeConflict, "namespace %s exists and is not a RolloutLab lab; not touching it", ns)
	}
	if cur.DeletionTimestamp != nil {
		return domain.E(domain.CodeConflict, "lab %s is still being removed", labID)
	}
	exp, err := strconv.ParseInt(cur.Labels[LabelLease], 10, 64)
	if err != nil || exp > domain.Now().Unix() {
		return domain.E(domain.CodeConflict, "lab %s is in use: an existing lab with this ID holds a live lease; not removing it", labID)
	}
	if err := k.Down(ctx, &Lab{ID: labID, Network: ns}); err != nil {
		return domain.Wrap(domain.CodeInternal, err, "remove stale lab %s", labID)
	}
	deadline := time.Now().Add(k.readyTimeout())
	for {
		_, err := k.Client.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if time.Now().After(deadline) {
			return domain.E(domain.CodeConflict, "stale lab %s is still being removed", labID)
		}
		if err := k.sleep(ctx); err != nil {
			return err
		}
	}
}

func (k *KubeRuntime) Reap(ctx context.Context, now time.Time, active func(string) bool) ([]string, error) {
	return k.ReapOwned(ctx, now, func(id string) Ownership {
		if active != nil && active(id) {
			return OwnerActive
		}
		return OwnerUnknown
	})
}

// ReapOwned deletes lab namespaces according to reapable, listing them all before owner is
// consulted (Reaper contract; RL-NFR-10, RL-FR-34).
func (k *KubeRuntime) ReapOwned(ctx context.Context, now time.Time, owner func(string) Ownership) ([]string, error) {
	if owner == nil {
		owner = func(string) Ownership { return OwnerUnknown }
	}
	list, err := k.Client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: LabelLab})
	if err != nil {
		return nil, err
	}
	var reaped []string
	for i := range list.Items {
		ns := &list.Items[i]
		if !labNamespace(ns) || ns.DeletionTimestamp != nil {
			continue
		}
		labID := ns.Annotations[LabelLab]
		if labID == "" {
			labID = ns.Labels[LabelLab]
		}
		exp, _ := strconv.ParseInt(ns.Labels[LabelLease], 10, 64)
		if !reapable(exp, now, owner(labID)) {
			continue
		}
		if err := k.Down(ctx, &Lab{ID: labID, Network: ns.Name}); err == nil {
			reaped = append(reaped, labID)
		}
	}
	sort.Strings(reaped)
	return reaped, nil
}
