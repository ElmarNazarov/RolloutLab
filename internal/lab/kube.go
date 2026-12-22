package lab

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// kind lab contexts only: RolloutLab never targets a non-lab cluster (no deploy endpoint, SD-06).
var labContext = regexp.MustCompile(`^kind-rolloutlab(-[a-z0-9-]{1,40})?$`)

// ValidateKubeContext refuses any context that is not a dedicated local kind lab cluster.
func ValidateKubeContext(ctx string, server string) error {
	if !labContext.MatchString(ctx) {
		return domain.E(domain.CodePolicyDenied, "kube context %q is not a RolloutLab kind lab (kind-rolloutlab[-name])", ctx)
	}
	if server != "" && !(strings.HasPrefix(server, "https://127.0.0.1:") || strings.HasPrefix(server, "https://localhost:") || strings.HasPrefix(server, "https://[::1]:")) {
		return domain.E(domain.CodePolicyDenied, "kube API server %q is not local", server)
	}
	return nil
}

type obj = map[string]any

// Labels used only by the Kubernetes lab (RL-FR-35).
const (
	// LabelNet is "on" while a pod is connected to the lab network; Partition sets it to "off",
	// which leaves the pod selected only by the namespace default-deny policy (RL-FR-19).
	LabelNet = "io.rolloutlab.net"
	// LabelAlias selects the pod of one replica alias (e.g. api-v1-0).
	LabelAlias = "io.rolloutlab.alias"
	// LabelPod selects one pod (the in-lab name of a replica).
	LabelPod = "io.rolloutlab.pod"
)

// KubeIDs is the numeric user and group a lab container runs as under restricted Pod Security.
type KubeIDs struct {
	UID int64 `json:"uid"`
	GID int64 `json:"gid"`
}

// DefaultInfraIDs is the user of the official postgres, rabbitmq, redis, valkey and mysql images;
// infrastructure images without a configured user run as it (RL-FR-35).
var DefaultInfraIDs = KubeIDs{UID: 999, GID: 999}

// KubeOptions shape the Kubernetes objects of a lab (RL-FR-35). They come from the worker's
// server-side configuration, never from a project or an imported bundle.
type KubeOptions struct {
	// ImageUsers maps an image (repository without tag or digest, full reference, or digest) to the
	// numeric user and group its container runs as. Infrastructure images without an entry run as
	// DefaultInfraIDs; application images without an entry run as their image USER (which must be
	// numeric and non-root: runAsNonRoot is always set).
	ImageUsers map[string]KubeIDs
	// WorkerNamespace and WorkerLabels identify the worker pods allowed to reach lab pods (traffic,
	// oracle queries). Empty WorkerNamespace: no ingress from outside the lab namespace.
	WorkerNamespace string
	WorkerLabels    map[string]string
	// PullPolicy of lab pods: Never (default; images must be present on the lab nodes) or IfNotPresent.
	PullPolicy string
	// NodeSelector places lab pods on dedicated lab nodes (e.g. rolloutlab.io/lab=true) and
	// Tolerations let them onto those nodes' taint (e.g. rolloutlab.io/lab=true:NoSchedule).
	NodeSelector map[string]string
	Tolerations  []KubeToleration
	// RequireDedicatedNodes makes the runner refuse a lab unless every node carrying the
	// NodeSelector labels is tainted for the lab only and one is Ready, and refuse any lab pod
	// scheduled elsewhere (labnodes.go; a namespace alone is not a security boundary).
	RequireDedicatedNodes bool
	// RunnerRole and RunnerServiceAccount ("namespace/name"): when set, every lab namespace gets a
	// RoleBinding of that ClusterRole to the worker's service account, so the worker holds pod,
	// exec and service rights only inside lab namespaces (Helm worker.labMode: kube).
	RunnerRole           string
	RunnerServiceAccount string
	// ProxyImage is the image holding the lab delay proxy binary at ProxyCommand (the RolloutLab
	// image; Helm sets it). Empty: delay faults are UNSUPPORTED on the kube lab (RL-FR-19).
	ProxyImage   string
	ProxyCommand string
}

// DefaultProxyCommand is the delay proxy binary in the RolloutLab image.
const DefaultProxyCommand = "/usr/local/bin/rolloutlab-labproxy"

func (o KubeOptions) proxyCommand() string {
	if o.ProxyCommand != "" {
		return o.ProxyCommand
	}
	return DefaultProxyCommand
}

// ParseImageUsers parses "image=uid:gid[,image=uid:gid...]" (ROLLOUTLAB_KUBE_IMAGE_USERS). The uid
// must be non-zero (restricted Pod Security); keys are image repositories, references or digests.
func ParseImageUsers(s string) (map[string]KubeIDs, error) {
	out := map[string]KubeIDs{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		u, g, ok2 := strings.Cut(v, ":")
		if !ok || !ok2 || strings.TrimSpace(k) == "" {
			return nil, domain.E(domain.CodeInvalidInput, "image user %q: want image=uid:gid", part)
		}
		uid, err1 := strconv.ParseInt(u, 10, 64)
		gid, err2 := strconv.ParseInt(g, 10, 64)
		if err1 != nil || err2 != nil || uid <= 0 || gid < 0 || uid > 1<<31-1 || gid > 1<<31-1 {
			return nil, domain.E(domain.CodeInvalidInput, "image user %q: uid must be 1..2147483647 and gid 0..2147483647", part)
		}
		out[strings.TrimSpace(k)] = KubeIDs{UID: uid, GID: gid}
	}
	return out, nil
}

// imageRepository strips the digest and tag of a reference ("postgres:17@sha256:..." -> "postgres").
func imageRepository(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

// idsFor returns the user a container runs as and whether one is set explicitly.
func (o KubeOptions) idsFor(c ContainerDecl) (KubeIDs, bool) {
	for _, k := range []string{c.Image, c.ImageRef, imageRepository(c.ImageRef), imageRepository(c.Image)} {
		if k == "" {
			continue
		}
		if ids, ok := o.ImageUsers[k]; ok {
			return ids, true
		}
	}
	if c.Engine == EngineKafka {
		// The apache/kafka image runs as its own user from the start (KafkaUser, RL-FR-16).
		return kafkaIDs, true
	}
	if infraRole(c.Role) {
		return DefaultInfraIDs, true
	}
	return KubeIDs{}, false
}

func (o KubeOptions) pullPolicy() string {
	if o.PullPolicy == "IfNotPresent" {
		return o.PullPolicy
	}
	return "Never"
}

func infraRole(role string) bool { return role == "database" || role == "broker" || role == "cache" }

// KubeNamespace is the namespace of a lab. Lab IDs may hold upper case, '.', '_' and 128
// characters: the namespace is derived from a hash (DNS-1123, case-sensitive IDs never collide)
// and the raw ID is kept as an annotation.
func KubeNamespace(labID string) string { return "rl-" + shortHash(labID, 20) }

// kubeLabObjects are the per-lab objects created before any pod: the namespace with restricted
// Pod Security enforced, a default-deny policy, the lab-network policy, a quota and the headless
// service that gives pods their hostnames (RL-FR-11, RL-FR-35). leaseUnix 0 omits the lease label.
func kubeLabObjects(m Manifest, o KubeOptions, leaseUnix int64) []obj {
	ns := KubeNamespace(m.LabID)
	labLbl := kubeLabelValue(m.LabID)
	ann := obj{LabelLab: m.LabID, LabelProject: m.Project}
	lbl := obj{LabelLab: labLbl, LabelProject: kubeLabelValue(m.Project)}
	nsLabels := obj{LabelLab: labLbl, LabelProject: kubeLabelValue(m.Project),
		"pod-security.kubernetes.io/enforce": "restricted", "pod-security.kubernetes.io/enforce-version": "latest",
		"pod-security.kubernetes.io/warn": "restricted", "pod-security.kubernetes.io/audit": "restricted"}
	if leaseUnix > 0 {
		nsLabels[LabelLease] = strconv.FormatInt(leaseUnix, 10)
	}
	onNet := obj{"matchLabels": obj{LabelNet: "on"}}
	dns := obj{"to": []obj{{"namespaceSelector": obj{"matchLabels": obj{"kubernetes.io/metadata.name": "kube-system"}}, "podSelector": obj{"matchLabels": obj{"k8s-app": "kube-dns"}}}},
		"ports": []obj{{"protocol": "UDP", "port": 53}, {"protocol": "TCP", "port": 53}}}
	from := []obj{{"podSelector": onNet}}
	if o.WorkerNamespace != "" {
		wl := obj{}
		for k, v := range o.WorkerLabels {
			wl[k] = v
		}
		from = append(from, obj{"namespaceSelector": obj{"matchLabels": obj{"kubernetes.io/metadata.name": o.WorkerNamespace}}, "podSelector": obj{"matchLabels": wl}})
	}
	out := []obj{{"apiVersion": "v1", "kind": "Namespace", "metadata": obj{"name": ns, "annotations": ann, "labels": nsLabels}}}
	if o.RunnerRole != "" {
		saNS, saName, _ := strings.Cut(o.RunnerServiceAccount, "/")
		out = append(out, obj{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": obj{"name": "lab-runner", "namespace": ns, "labels": lbl},
			"roleRef":  obj{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": o.RunnerRole},
			"subjects": []obj{{"kind": "ServiceAccount", "name": saName, "namespace": saNS}}})
	}
	return append(out, []obj{
		// Every pod is isolated; a pod gets connectivity only while it carries LabelNet=on.
		{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": obj{"name": "lab-default-deny", "namespace": ns, "labels": lbl},
			"spec": obj{"podSelector": obj{}, "policyTypes": []string{"Ingress", "Egress"}}},
		{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": obj{"name": "lab-isolation", "namespace": ns, "labels": lbl},
			"spec": obj{"podSelector": onNet, "policyTypes": []string{"Ingress", "Egress"},
				"ingress": []obj{{"from": from}},
				"egress":  []obj{{"to": []obj{{"podSelector": onNet}}}, dns}}},
		{"apiVersion": "v1", "kind": "ResourceQuota", "metadata": obj{"name": "lab-quota", "namespace": ns, "labels": lbl},
			"spec": obj{"hard": obj{"pods": "64", "limits.memory": "16Gi", "limits.cpu": "16", "services": "64"}}},
		{"apiVersion": "v1", "kind": "Service", "metadata": obj{"name": "lab", "namespace": ns, "labels": lbl},
			"spec": obj{"clusterIP": "None", "publishNotReadyAddresses": true, "selector": obj{LabelLab: labLbl}}},
	}...)
}

// kubePodName is the pod (and hostname) of a container; services and workers get one per replica.
func kubePodName(c ContainerDecl, index int) string {
	if c.Role == "service" || c.Role == "worker" {
		return dnsLabel(fmt.Sprintf("%s-%d", c.Name, index))
	}
	return dnsLabel(c.Name)
}

// kubeImageVolumes are the image VOLUMEs of a container, which the Kubernetes API cannot discover:
// the VOLUME paths recorded with the image's release pin plus the known data directories of
// infrastructure images. The Docker lab reads them from the image (RL-FR-35).
func kubeImageVolumes(c ContainerDecl) []string {
	out := infraImageVolumes(c)
	for _, v := range c.ImageVolumes {
		if !slices.Contains(out, v.Path) {
			out = append(out, v.Path)
		}
	}
	return out
}

// infraImageVolumes are the data directories of the infrastructure images the lab drives.
func infraImageVolumes(c ContainerDecl) []string {
	switch c.Role {
	case "database":
		if c.Engine == EngineMySQL {
			return []string{"/var/lib/mysql"}
		}
		return []string{kubePGMount}
	case "broker":
		if c.Engine == EngineKafka {
			return kafkaImageVolumes
		}
		return []string{"/var/lib/rabbitmq"}
	case "cache":
		if c.Engine == EngineMemcached {
			// The memcached image declares no VOLUME and writes nothing (RL-FR-17).
			return nil
		}
		return []string{"/data"}
	}
	return nil
}

// kafkaImageVolumes are the VOLUMEs of the apache/kafka image, which the Docker lab finds by
// inspecting the image and mounts as capped tmpfs (RL-FR-16, RL-FR-35).
var kafkaImageVolumes = []string{"/etc/kafka/secrets", "/mnt/shared/config", "/var/lib/kafka/data"}

// kafkaIDs is KafkaUser as pod user and group.
var kafkaIDs = KubeIDs{UID: 1000, GID: 1000}

// kubeResources caps a lab container by its limits, like the Docker lab, and requests only a
// small share for scheduling: Docker reserves nothing, and requests equal to the limits would
// keep a lab off any node without its summed limits free (RL-FR-35, RL-NFR-12).
func kubeResources(memMB int, cpus float64) obj {
	reqMB := max(memMB/4, 16)
	return obj{
		"limits":   obj{"memory": fmt.Sprintf("%dMi", memMB), "cpu": fmt.Sprint(cpus)},
		"requests": obj{"memory": fmt.Sprintf("%dMi", reqMB), "cpu": kubeCPURequest},
	}
}

// kubeCPURequest is the CPU every lab container requests.
const kubeCPURequest = "50m"

// kubePod renders one lab pod under restricted Pod Security: non-root, no privilege escalation,
// all capabilities dropped, RuntimeDefault seccomp, read-only root filesystem, no service account
// token, and exactly the writable paths of the Docker lab as size-capped memory emptyDirs
// (writablePaths; RL-FR-11, RL-NFR-12, RL-FR-35).
// A proxied pod (behind a delay proxy, RL-FR-19) carries none of the labels in-lab names select:
// its proxy pod holds them (kubeProxyPod).
func kubePod(m Manifest, c ContainerDecl, index int, alias string, o KubeOptions, proxied ...bool) obj {
	ns := KubeNamespace(m.LabID)
	labLbl := kubeLabelValue(m.LabID)
	pod := kubePodName(c, index)
	env := []obj{}
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, obj{"name": k, "value": c.Env[k]})
	}
	mem := c.MemoryMB
	if mem == 0 {
		mem = 512
	}
	sc := obj{"allowPrivilegeEscalation": false, "capabilities": obj{"drop": []string{"ALL"}}, "seccompProfile": obj{"type": "RuntimeDefault"},
		"runAsNonRoot": true, "readOnlyRootFilesystem": true}
	podSC := obj{"runAsNonRoot": true, "seccompProfile": obj{"type": "RuntimeDefault"}}
	if ids, ok := o.idsFor(c); ok {
		sc["runAsUser"], sc["runAsGroup"] = ids.UID, ids.GID
		podSC["fsGroup"] = ids.GID
	}
	if c.Role == "database" && c.Engine != EngineMySQL {
		// PGDATA is a subdirectory of the data mount so initdb can own it.
		env = append(env, obj{"name": "PGDATA", "value": kubePGMount + "/pgdata"})
	}
	paths := writablePaths(c, kubeImageVolumes(c))
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	var volumes, mounts []obj
	for j, p := range sorted {
		n := fmt.Sprintf("w%d", j)
		volumes = append(volumes, obj{"name": n, "emptyDir": obj{"medium": "Memory", "sizeLimit": fmt.Sprintf("%dMi", paths[p])}})
		mounts = append(mounts, obj{"name": n, "mountPath": p})
	}
	ctr := obj{"name": "main", "image": c.Image, "imagePullPolicy": o.pullPolicy(), "env": env, "securityContext": sc,
		"resources": kubeResources(mem, max(c.CPUs, 0.5))}
	if len(mounts) > 0 {
		ctr["volumeMounts"] = mounts
	}
	if len(c.Command) > 0 {
		ctr["args"] = c.Command
	}
	podLabels := obj{LabelLab: labLbl, LabelRole: c.Role, LabelNet: "on", LabelPod: pod}
	if len(proxied) == 0 || !proxied[0] {
		for k, v := range kubeNameLabels(c, alias) {
			podLabels[k] = v
		}
	}
	spec := obj{"automountServiceAccountToken": false, "enableServiceLinks": false, "restartPolicy": "Never",
		"hostname": pod, "subdomain": "lab", "securityContext": podSC, "containers": []obj{ctr}}
	if len(volumes) > 0 {
		spec["volumes"] = volumes
	}
	o.placePod(spec)
	return obj{"apiVersion": "v1", "kind": "Pod",
		"metadata": obj{"name": pod, "namespace": ns, "labels": podLabels, "annotations": obj{LabelLab: m.LabID}},
		"spec":     spec}
}

// kubeNameLabels are the labels the services of a container's in-lab names select (kubeAliases).
func kubeNameLabels(c ContainerDecl, alias string) obj {
	l := obj{"app": kubeLabelValue(c.Name)}
	if c.Service != "" {
		l[LabelService] = kubeLabelValue(c.Service)
		l[LabelVersion] = kubeLabelValue(c.Version)
	}
	if alias != "" {
		l[LabelAlias] = kubeLabelValue(alias)
	}
	return l
}

// kubeProxyPodName is the pod of the delay proxy in front of a pod.
func kubeProxyPodName(target string) string { return dnsLabel(target + "-lp") }

// kubeProxyPod renders the delay proxy in front of a target pod (RL-FR-19, ADR 0007): it holds the
// target's in-lab names (the labels their services select) and forwards the target's port(s) to
// the target pod's IP. Restricted like every lab pod, as user 65534, no token, only /run writable
// (1 MiB); its latency is set by exec'ing the proxy binary with a fixed argv.
func kubeProxyPod(m Manifest, c ContainerDecl, target, targetIP, alias string, o KubeOptions) obj {
	name := kubeProxyPodName(target)
	args := []string{"serve"}
	for _, p := range proxyPorts(c) {
		args = append(args, "-route", fmt.Sprintf("%d=%s:%d", p, targetIP, p))
	}
	labels := obj{LabelLab: kubeLabelValue(m.LabID), LabelRole: RoleProxy, LabelNet: "on", LabelPod: name}
	for k, v := range kubeNameLabels(c, alias) {
		labels[k] = v
	}
	nobody := int64(65534)
	sc := obj{"allowPrivilegeEscalation": false, "capabilities": obj{"drop": []string{"ALL"}}, "seccompProfile": obj{"type": "RuntimeDefault"},
		"runAsNonRoot": true, "readOnlyRootFilesystem": true, "runAsUser": nobody, "runAsGroup": nobody}
	spec := obj{"automountServiceAccountToken": false, "enableServiceLinks": false, "restartPolicy": "Never",
		"securityContext": obj{"runAsNonRoot": true, "seccompProfile": obj{"type": "RuntimeDefault"}},
		"containers": []obj{{"name": "main", "image": o.ProxyImage, "imagePullPolicy": o.pullPolicy(), "command": []string{o.proxyCommand()}, "args": args,
			"securityContext": sc, "volumeMounts": []obj{{"name": "run", "mountPath": "/run"}},
			"resources": kubeResources(64, 0.5)}},
		"volumes": []obj{{"name": "run", "emptyDir": obj{"medium": "Memory", "sizeLimit": "1Mi"}}}}
	o.placePod(spec)
	return obj{"apiVersion": "v1", "kind": "Pod",
		"metadata": obj{"name": name, "namespace": KubeNamespace(m.LabID), "labels": labels, "annotations": obj{LabelLab: m.LabID}},
		"spec":     spec}
}

// kubeAlias is one in-lab name and the selector of the pods it resolves to.
type kubeAlias struct {
	Name     string // declared alias
	Service  string // Kubernetes service name (equal to Name when Name is a DNS-1035 label)
	Selector obj
}

var dns1035 = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

// kubeAliases are the in-lab names of a container, as on the Docker lab network: infrastructure
// and fixed services by their declared name; replicas by "<svc>-<ver>-<i>", "<svc>-<ver>" and
// "<svc>" (RL-FR-12, RL-FR-35).
func kubeAliases(c ContainerDecl, index int) []kubeAlias {
	if !(c.Role == "service" || c.Role == "worker") || isFixed(c) {
		return []kubeAlias{{Name: c.Name, Service: kubeServiceName(c.Name), Selector: obj{"app": kubeLabelValue(c.Name)}}}
	}
	one := fmt.Sprintf("%s-%s-%d", c.Service, c.Version, index)
	ver := c.Service + "-" + c.Version
	return []kubeAlias{
		{Name: one, Service: kubeServiceName(one), Selector: obj{LabelAlias: kubeLabelValue(one)}},
		{Name: ver, Service: kubeServiceName(ver), Selector: obj{LabelService: kubeLabelValue(c.Service), LabelVersion: kubeLabelValue(c.Version)}},
		{Name: c.Service, Service: kubeServiceName(c.Service), Selector: obj{LabelService: kubeLabelValue(c.Service)}},
	}
}

// kubeServiceName keeps a DNS-1035 name and otherwise derives one; a derived name means peers
// addressing the declared name do not resolve it (reported as UNKNOWN by the runtime).
func kubeServiceName(s string) string {
	if dns1035.MatchString(s) {
		return s
	}
	n := dnsLabel(s)
	if n[0] >= '0' && n[0] <= '9' {
		n = "s" + n
		if len(n) > 63 {
			n = n[:63]
		}
	}
	return n
}

// kubeService renders the headless service of an alias. Headless: DNS answers with pod IPs, so
// partitions act on pod traffic directly and no port has to be declared.
func kubeService(m Manifest, a kubeAlias, port int) obj {
	spec := obj{"clusterIP": "None", "publishNotReadyAddresses": true, "selector": a.Selector}
	if port > 0 {
		spec["ports"] = []obj{{"port": port, "targetPort": port}}
	}
	return obj{"apiVersion": "v1", "kind": "Service", "metadata": obj{"name": a.Service, "namespace": KubeNamespace(m.LabID),
		"labels": obj{LabelLab: kubeLabelValue(m.LabID), LabelProject: kubeLabelValue(m.Project)}, "annotations": obj{LabelAlias: a.Name}}, "spec": spec}
}

// KubeObjects renders a lab manifest as Kubernetes objects: a dedicated namespace, default-deny
// egress/ingress except the lab network, quotas, one Pod per replica (version-directed addressing)
// and headless Services for every in-lab name. Replicas are listed explicitly via `replicas`.
func KubeObjects(m Manifest, replicas map[string]int) ([]obj, error) {
	return KubeObjectsWith(m, replicas, KubeOptions{})
}

// KubeObjectsWith is KubeObjects with explicit options (worker identity, image users).
func KubeObjectsWith(m Manifest, replicas map[string]int, o KubeOptions) ([]obj, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	out := kubeLabObjects(m, o, 0)
	names := make([]string, 0, len(m.Containers))
	byName := map[string]ContainerDecl{}
	for _, c := range m.Containers {
		names = append(names, c.Name)
		byName[c.Name] = c
	}
	sort.Strings(names)
	seenSvc := map[string]bool{}
	for _, n := range names {
		c := byName[n]
		count := 1
		if (c.Role == "service" || c.Role == "worker") && !isFixed(c) {
			count = replicas[c.Name]
		}
		for i := 0; i < count; i++ {
			aliases := kubeAliases(c, i)
			alias := ""
			if (c.Role == "service" || c.Role == "worker") && !isFixed(c) {
				alias = aliases[0].Name
			}
			out = append(out, kubePod(m, c, i, alias, o))
			for _, a := range aliases {
				if !seenSvc[a.Service] {
					seenSvc[a.Service] = true
					out = append(out, kubeService(m, a, c.Port))
				}
			}
		}
	}
	return out, nil
}

const kubePGMount = "/var/lib/postgresql/data"

func shortHash(s string, n int) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:n]
}

var kubeLabelOK = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?)?$`)

// kubeLabelValue keeps a valid label value and replaces any other by a stable hash.
func kubeLabelValue(s string) string {
	if kubeLabelOK.MatchString(s) {
		return s
	}
	return "h-" + shortHash(s, 40)
}

var dnsLabelOK = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// dnsLabel keeps a valid DNS-1123 label and otherwise derives one (lower-cased, invalid
// characters replaced, hash suffix so distinct names stay distinct).
func dnsLabel(s string) string {
	if dnsLabelOK.MatchString(s) {
		return s
	}
	b := []byte(strings.ToLower(s))
	for i, ch := range b {
		if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9') {
			b[i] = '-'
		}
	}
	base := strings.Trim(string(b), "-")
	if len(base) > 40 {
		base = strings.Trim(base[:40], "-")
	}
	if base == "" {
		base = "x"
	}
	return base + "-" + shortHash(s, 12)
}

// KubeYAML renders the objects as a multi-document YAML stream.
func KubeYAML(objs []obj) ([]byte, error) {
	var b strings.Builder
	for i, o := range objs {
		if i > 0 {
			b.WriteString("---\n")
		}
		y, err := yaml.Marshal(o)
		if err != nil {
			return nil, err
		}
		b.Write(y)
	}
	return []byte(b.String()), nil
}
