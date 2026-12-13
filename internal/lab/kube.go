package lab

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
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

// KubeObjects renders a lab manifest as Kubernetes objects: a dedicated namespace, default-deny
// egress/ingress except intra-namespace, quotas, one Pod per replica (version-directed addressing)
// and Services for infrastructure. Replicas are listed explicitly via `replicas`.
func KubeObjects(m Manifest, replicas map[string]int) ([]obj, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	// Lab IDs may hold upper case, '.', '_' and 128 characters: the namespace is derived from a
	// hash (DNS-1123, case-sensitive IDs never collide) and the raw ID is kept as an annotation.
	ns := "rl-" + shortHash(m.LabID, 20)
	labLbl := kubeLabelValue(m.LabID)
	ann := obj{LabelLab: m.LabID, LabelProject: m.Project}
	lbl := obj{LabelLab: labLbl, LabelProject: kubeLabelValue(m.Project)}
	out := []obj{
		{"apiVersion": "v1", "kind": "Namespace", "metadata": obj{"name": ns, "annotations": ann, "labels": obj{
			LabelLab: labLbl, "pod-security.kubernetes.io/enforce": "restricted"}}},
		{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": obj{"name": "lab-isolation", "namespace": ns, "labels": lbl},
			"spec": obj{"podSelector": obj{}, "policyTypes": []string{"Ingress", "Egress"},
				"ingress": []obj{{"from": []obj{{"podSelector": obj{}}}}},
				"egress":  []obj{{"to": []obj{{"podSelector": obj{}}}}, {"to": []obj{{"namespaceSelector": obj{"matchLabels": obj{"kubernetes.io/metadata.name": "kube-system"}}, "podSelector": obj{"matchLabels": obj{"k8s-app": "kube-dns"}}}}, "ports": []obj{{"protocol": "UDP", "port": 53}}}}}},
		{"apiVersion": "v1", "kind": "ResourceQuota", "metadata": obj{"name": "lab-quota", "namespace": ns, "labels": lbl},
			"spec": obj{"hard": obj{"pods": "64", "limits.memory": "16Gi", "limits.cpu": "16"}}},
	}
	names := make([]string, 0, len(m.Containers))
	byName := map[string]ContainerDecl{}
	for _, c := range m.Containers {
		names = append(names, c.Name)
		byName[c.Name] = c
	}
	sort.Strings(names)
	for _, n := range names {
		c := byName[n]
		count := 1
		if (c.Role == "service" || c.Role == "worker") && !isFixed(c) {
			count = replicas[c.Name]
		}
		for i := 0; i < count; i++ {
			pod := dnsLabel(c.Name)
			if c.Role == "service" || c.Role == "worker" {
				pod = dnsLabel(fmt.Sprintf("%s-%d", c.Name, i))
			}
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
			// Restricted PSA for every pod: non-root (infra images run as their own uid 999),
			// no privilege escalation, all capabilities dropped, RuntimeDefault seccomp.
			sc := obj{"allowPrivilegeEscalation": false, "capabilities": obj{"drop": []string{"ALL"}}, "seccompProfile": obj{"type": "RuntimeDefault"},
				"runAsNonRoot": true}
			podSC := obj{"runAsNonRoot": true, "seccompProfile": obj{"type": "RuntimeDefault"}}
			var volumes, mounts []obj
			infra := c.Role == "database" || c.Role == "broker" || c.Role == "cache"
			// Read-only rootfs for every pod, infrastructure included; writable paths are
			// size-capped emptyDirs (RL-FR-11, RL-NFR-12).
			sc["readOnlyRootFilesystem"] = true
			tmpPaths := append([]string{}, c.Tmpfs...)
			if infra {
				sc["runAsUser"], sc["runAsGroup"] = infraUID, infraUID
				podSC["fsGroup"] = infraUID
				tmpPaths = append(tmpPaths, kubeInfraWritable[c.Role]...)
				tmpPaths = append(tmpPaths, infraRuntimeDirs[c.Role]...)
				tmpPaths = append(tmpPaths, "/run")
			}
			if c.Role == "database" {
				// Size-capped data directory; PGDATA is a subdirectory so initdb can own it.
				volumes = append(volumes, obj{"name": "data", "emptyDir": obj{"sizeLimit": fmt.Sprintf("%dMi", dataTmpfsMB(c))}})
				mounts = append(mounts, obj{"name": "data", "mountPath": kubePGMount})
				env = append(env, obj{"name": "PGDATA", "value": kubePGMount + "/pgdata"})
			}
			seenPath := map[string]bool{}
			for j, t := range tmpPaths {
				if seenPath[t] {
					continue
				}
				seenPath[t] = true
				n := fmt.Sprintf("tmp%d", j)
				volumes = append(volumes, obj{"name": n, "emptyDir": obj{"medium": "Memory", "sizeLimit": fmt.Sprintf("%dMi", DefaultTmpfsMB)}})
				mounts = append(mounts, obj{"name": n, "mountPath": t})
			}
			ctr := obj{"name": "main", "image": c.Image, "env": env, "securityContext": sc,
				"resources": obj{"limits": obj{"memory": fmt.Sprintf("%dMi", mem), "cpu": fmt.Sprint(max(c.CPUs, 0.5))}}}
			if len(mounts) > 0 {
				ctr["volumeMounts"] = mounts
			}
			if len(c.Command) > 0 {
				ctr["args"] = c.Command
			}
			podLabels := obj{LabelLab: labLbl, LabelRole: c.Role, "app": kubeLabelValue(c.Name)}
			if c.Service != "" {
				podLabels[LabelService] = kubeLabelValue(c.Service)
				podLabels[LabelVersion] = kubeLabelValue(c.Version)
			}
			spec := obj{"automountServiceAccountToken": false, "enableServiceLinks": false, "restartPolicy": "Never",
				"hostname": pod, "subdomain": "lab", "securityContext": podSC, "containers": []obj{ctr}}
			if len(volumes) > 0 {
				spec["volumes"] = volumes
			}
			out = append(out, obj{"apiVersion": "v1", "kind": "Pod",
				"metadata": obj{"name": pod, "namespace": ns, "labels": podLabels, "annotations": obj{LabelLab: m.LabID}},
				"spec":     spec})
		}
		if c.Role == "database" || c.Role == "broker" || c.Role == "cache" || isFixed(c) {
			out = append(out, obj{"apiVersion": "v1", "kind": "Service", "metadata": obj{"name": dnsLabel(c.Name), "namespace": ns, "labels": lbl},
				"spec": obj{"selector": obj{"app": kubeLabelValue(c.Name)}, "ports": []obj{{"port": max(c.Port, 1), "targetPort": max(c.Port, 1)}}}})
		}
	}
	out = append(out, obj{"apiVersion": "v1", "kind": "Service", "metadata": obj{"name": "lab", "namespace": ns, "labels": lbl},
		"spec": obj{"clusterIP": "None", "selector": obj{LabelLab: labLbl}}})
	return out, nil
}

// infraUID is the non-root uid of the official postgres, rabbitmq and redis images.
const infraUID = 999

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

// kubeInfraWritable are the data directories of infrastructure images (their image VOLUMEs, which
// a pod spec cannot discover); the database data dir has its own sized mount.
var kubeInfraWritable = map[string][]string{
	"broker": {"/var/lib/rabbitmq"},
	"cache":  {"/data"},
}
