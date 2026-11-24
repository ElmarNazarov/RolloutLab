package lab

import (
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
	ns := "rl-" + strings.ToLower(m.LabID)
	lbl := obj{LabelLab: m.LabID, LabelProject: m.Project}
	out := []obj{
		{"apiVersion": "v1", "kind": "Namespace", "metadata": obj{"name": ns, "labels": obj{
			LabelLab: m.LabID, "pod-security.kubernetes.io/enforce": "restricted"}}},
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
		if c.Role == "service" || c.Role == "worker" {
			count = replicas[c.Name]
		}
		for i := 0; i < count; i++ {
			pod := c.Name
			if c.Role == "service" || c.Role == "worker" {
				pod = fmt.Sprintf("%s-%d", c.Name, i)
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
			sc := obj{"allowPrivilegeEscalation": false, "capabilities": obj{"drop": []string{"ALL"}}, "seccompProfile": obj{"type": "RuntimeDefault"}}
			if c.Role == "service" || c.Role == "worker" {
				sc["runAsNonRoot"] = true
			}
			ctr := obj{"name": "main", "image": c.Image, "env": env, "securityContext": sc,
				"resources": obj{"limits": obj{"memory": fmt.Sprintf("%dMi", mem), "cpu": fmt.Sprint(max(c.CPUs, 0.5))}}}
			if len(c.Command) > 0 {
				ctr["args"] = c.Command
			}
			podLabels := obj{LabelLab: m.LabID, LabelRole: c.Role, "app": c.Name}
			if c.Service != "" {
				podLabels[LabelService] = c.Service
				podLabels[LabelVersion] = c.Version
			}
			out = append(out, obj{"apiVersion": "v1", "kind": "Pod",
				"metadata": obj{"name": pod, "namespace": ns, "labels": podLabels},
				"spec": obj{"automountServiceAccountToken": false, "enableServiceLinks": false, "restartPolicy": "Never",
					"hostname": pod, "subdomain": "lab", "containers": []obj{ctr}}})
		}
		if c.Role == "database" || c.Role == "broker" || c.Role == "cache" {
			out = append(out, obj{"apiVersion": "v1", "kind": "Service", "metadata": obj{"name": c.Name, "namespace": ns, "labels": lbl},
				"spec": obj{"selector": obj{"app": c.Name}, "ports": []obj{{"port": c.Port, "targetPort": c.Port}}}})
		}
	}
	out = append(out, obj{"apiVersion": "v1", "kind": "Service", "metadata": obj{"name": "lab", "namespace": ns, "labels": lbl},
		"spec": obj{"clusterIP": "None", "selector": obj{LabelLab: m.LabID}}})
	return out, nil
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
