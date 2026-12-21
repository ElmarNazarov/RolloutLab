package inventory

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// TopoService is one discovered workload in a topology manifest.
type TopoService struct {
	Name           string `json:"name"`
	Role           string `json:"role"` // service|worker|job|database|broker|cache
	Kind           string `json:"kind"` // http|worker|job
	Image          string `json:"image"`
	Replicas       int    `json:"replicas"`
	MaxSurge       int    `json:"maxSurge"`
	MaxUnavailable int    `json:"maxUnavailable"`
	Port           int    `json:"port,omitempty"`
	Health         string `json:"health,omitempty"`
	// Protocol is http (default) or grpc; a grpc service is ready when grpc.health.v1 reports
	// SERVING (RL-FR-15, RL-FR-11).
	Protocol  string            `json:"protocol,omitempty"`
	Owner     string            `json:"owner"`
	Env       map[string]string `json:"env,omitempty"`
	DependsOn []string          `json:"dependsOn,omitempty"`
	Source    string            `json:"source"`
	Flags     map[string]string `json:"flags,omitempty"`
	// Writable lists the paths the workload declares it writes (compose tmpfs and named-volume
	// targets, Kubernetes emptyDir mounts, the rolloutlab.io/writable-paths label). The lab gives
	// each a size-capped tmpfs over a read-only rootfs (RL-FR-11, RL-NFR-12).
	Writable []string `json:"writablePaths,omitempty"`
}

// MaxWritablePaths caps the declared writable paths of one workload (the lab adds /tmp; the lab
// manifest allows eight tmpfs mounts per container).
const MaxWritablePaths = 7

var writablePathRE = regexp.MustCompile(`^/[A-Za-z0-9/_.-]{1,128}$`)

// writablePaths normalises declared writable paths and reports the unsafe ones: they must be
// clean absolute paths, not the root and not under /proc, /sys or /dev.
func writablePaths(in []string, bad func(string, ...any)) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		clean := path.Clean(p)
		switch {
		case !writablePathRE.MatchString(p) || clean != p || clean == "/":
			bad("writable path %q must be a clean absolute path", p)
			continue
		case clean == "/proc" || clean == "/sys" || clean == "/dev" || strings.HasPrefix(clean, "/proc/") || strings.HasPrefix(clean, "/sys/") || strings.HasPrefix(clean, "/dev/"):
			bad("writable path %q is a kernel filesystem", p)
			continue
		}
		out = append(out, clean)
	}
	sort.Strings(out)
	if len(out) > MaxWritablePaths {
		bad("%d writable paths declared (at most %d)", len(out), MaxWritablePaths)
		out = out[:MaxWritablePaths]
	}
	return out
}

// labelPaths splits the rolloutlab.io/writable-paths label (comma separated).
func labelPaths(v string) []string {
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}

func validProtocol(p string) bool { return p == "" || p == "http" || p == "grpc" }

// healthPath allows an absolute path with an optional query; no userinfo, scheme, authority,
// backslash or whitespace, so the probe URL always stays on the lab instance (RL-FR-11, SD-05).
var healthPath = regexp.MustCompile(`^/([A-Za-z0-9._~!$&'()*+,;=:%/-]*)(\?[A-Za-z0-9._~!$&'()*+,;=:%/?-]*)?$`)

// ValidHealthPath reports whether p is safe to append to http://<lab-host>:<port>.
func ValidHealthPath(p string) bool {
	return len(p) <= 256 && healthPath.MatchString(p) && !strings.HasPrefix(p, "//")
}

// HostileError lists every rejected manifest setting (RL-FR-11, RL-T-10).
type HostileError struct{ Findings []string }

func (h *HostileError) Error() string {
	return "manifest rejected: " + strings.Join(h.Findings, "; ")
}

func asStringMap(v any) map[string]string {
	out := map[string]string{}
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if x == nil {
				out[k] = ""
			} else {
				out[k] = fmt.Sprint(x)
			}
		}
	case []any:
		for _, x := range t {
			s := fmt.Sprint(x)
			if k, val, ok := strings.Cut(s, "="); ok {
				out[k] = val
			} else {
				out[s] = ""
			}
		}
	}
	return out
}

func asStrings(v any) []string {
	var out []string
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			out = append(out, fmt.Sprint(x))
		}
	case map[string]any:
		for k := range t {
			out = append(out, k)
		}
	case string:
		out = []string{t}
	}
	sort.Strings(out)
	return out
}

func roleOf(image, label string) string {
	if label != "" {
		return label
	}
	img := strings.ToLower(image)
	switch {
	case strings.HasPrefix(img, "postgres") || strings.HasPrefix(img, "mysql") || strings.HasPrefix(img, "mariadb"):
		return "database"
	case strings.Contains(img, "kafka") || strings.Contains(img, "rabbitmq") || strings.Contains(img, "redpanda"):
		return "broker"
	case strings.HasPrefix(img, "redis") || strings.HasPrefix(img, "valkey"):
		return "cache"
	}
	return "service"
}

// ParseCompose parses a Compose v2 file, rejecting host-escaping settings before anything runs.
func ParseCompose(b []byte, source string) ([]TopoService, error) {
	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
		Networks map[string]map[string]any `yaml:"networks"`
		Volumes  map[string]any            `yaml:"volumes"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "%s: invalid compose YAML", source)
	}
	if len(doc.Services) == 0 {
		return nil, domain.E(domain.CodeInvalidInput, "%s: no services", source)
	}
	var hostile []string
	for n, net := range doc.Networks {
		if ext, ok := net["external"]; ok && fmt.Sprint(ext) == "true" {
			hostile = append(hostile, fmt.Sprintf("network %s is external", n))
		}
		if d, ok := net["driver"]; ok && fmt.Sprint(d) == "host" {
			hostile = append(hostile, fmt.Sprintf("network %s uses host driver", n))
		}
	}
	var out []TopoService
	names := make([]string, 0, len(doc.Services))
	for n := range doc.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		s := doc.Services[name]
		bad := func(f string, a ...any) { hostile = append(hostile, fmt.Sprintf("%s: ", name)+fmt.Sprintf(f, a...)) }
		if v, ok := s["privileged"]; ok && fmt.Sprint(v) == "true" {
			bad("privileged container")
		}
		for _, k := range []string{"cap_add", "devices", "device_cgroup_rules"} {
			if _, ok := s[k]; ok {
				bad("%s is not allowed", k)
			}
		}
		for _, k := range []string{"network_mode", "pid", "ipc", "userns_mode", "uts", "cgroup"} {
			if v, ok := s[k]; ok && strings.HasPrefix(fmt.Sprint(v), "host") || ok && strings.HasPrefix(fmt.Sprint(v), "container:") {
				bad("%s=%v shares a host/foreign namespace", k, v)
			}
		}
		if v, ok := s["security_opt"]; ok {
			for _, o := range asStrings(v) {
				if strings.Contains(o, "unconfined") || strings.Contains(o, "no-new-privileges:false") {
					bad("security_opt %s", o)
				}
			}
		}
		if v, ok := s["volumes"]; ok {
			for _, vol := range volumeSources(v) {
				if strings.Contains(vol, "docker.sock") {
					bad("mounts the Docker socket")
				} else if strings.HasPrefix(vol, "/") || strings.HasPrefix(vol, ".") || strings.HasPrefix(vol, "~") || (len(vol) > 1 && vol[1] == ':') {
					bad("host bind mount %s", vol)
				}
			}
		}
		declared := labelPaths(asStringMap(s["labels"])["rolloutlab.io/writable-paths"])
		for _, t := range asStrings(s["tmpfs"]) {
			if i := strings.IndexByte(t, ':'); i >= 0 {
				t = t[:i] // "/path:size=64m"
			}
			declared = append(declared, t)
		}
		if v, ok := s["volumes"]; ok {
			declared = append(declared, namedVolumeTargets(v)...)
		}
		writable := writablePaths(declared, bad)
		if _, ok := s["build"]; ok && s["image"] == nil {
			bad("build without image: the lab only runs pinned images")
		}
		labels := asStringMap(s["labels"])
		image := fmt.Sprint(s["image"])
		ts := TopoService{
			Name: name, Image: image, Replicas: 1, MaxSurge: 1, MaxUnavailable: 0,
			Role: roleOf(image, labels["rolloutlab.io/role"]), Kind: labels["rolloutlab.io/kind"],
			Health: labels["rolloutlab.io/health"], Protocol: labels["rolloutlab.io/protocol"], Owner: labels["rolloutlab.io/owner"],
			Env: asStringMap(s["environment"]), DependsOn: asStrings(s["depends_on"]), Source: source,
			Writable: writable,
		}
		if ts.Kind == "" {
			ts.Kind = "http"
			if ts.Role == "worker" {
				ts.Kind = "worker"
			}
		}
		if p, err := strconv.Atoi(labels["rolloutlab.io/port"]); err == nil {
			ts.Port = p
		}
		if d, ok := s["deploy"].(map[string]any); ok {
			if r, ok := d["replicas"].(int); ok {
				ts.Replicas = r
			}
			if uc, ok := d["update_config"].(map[string]any); ok {
				par := 1
				if p, ok := uc["parallelism"].(int); ok && p > 0 {
					par = p
				}
				if fmt.Sprint(uc["order"]) == "start-first" {
					ts.MaxSurge, ts.MaxUnavailable = par, 0
				} else {
					ts.MaxSurge, ts.MaxUnavailable = 0, par
				}
			}
		}
		if ts.Owner == "" {
			ts.Owner = "UNKNOWN"
		}
		if ts.Health != "" && !ValidHealthPath(ts.Health) {
			bad("health path %q must be an absolute path on the service (no host, scheme or '@')", ts.Health)
		}
		if !validProtocol(ts.Protocol) {
			bad("protocol %q must be http or grpc", ts.Protocol)
		}
		if ts.Replicas < 0 || ts.Replicas > 16 {
			bad("replicas %d outside lab cap 0..16", ts.Replicas)
		}
		out = append(out, ts)
	}
	if len(hostile) > 0 {
		return out, &HostileError{Findings: hostile}
	}
	return out, nil
}

func volumeSources(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, x := range l {
		switch t := x.(type) {
		case string:
			src, _, _ := strings.Cut(t, ":")
			out = append(out, src)
		case map[string]any:
			if fmt.Sprint(t["type"]) == "bind" || strings.Contains(fmt.Sprint(t["source"]), "/") {
				out = append(out, fmt.Sprint(t["source"]))
			}
		}
	}
	return out
}

// namedVolumeTargets returns the container paths of writable named-volume and tmpfs mounts (host
// binds are rejected elsewhere); in the lab each becomes a size-capped tmpfs.
func namedVolumeTargets(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, x := range l {
		switch t := x.(type) {
		case string:
			parts := strings.Split(t, ":")
			if len(parts) < 2 || strings.HasPrefix(parts[0], "/") || strings.HasPrefix(parts[0], ".") || strings.HasPrefix(parts[0], "~") {
				continue
			}
			if len(parts) > 2 && strings.Contains(parts[2], "ro") {
				continue
			}
			out = append(out, parts[1])
		case map[string]any:
			typ := fmt.Sprint(t["type"])
			if (typ == "volume" || typ == "tmpfs") && fmt.Sprint(t["read_only"]) != "true" && t["target"] != nil {
				out = append(out, fmt.Sprint(t["target"]))
			}
		}
	}
	return out
}

// ParseKubernetes parses multi-document manifests: Deployments, StatefulSets, Jobs, Services and
// ConfigMaps (flags). Host-escaping pod settings are rejected.
func ParseKubernetes(b []byte, source string) ([]TopoService, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var out []TopoService
	var hostile []string
	flags := map[string]string{}
	for i := 0; i < 500; i++ {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, domain.Wrap(domain.CodeInvalidInput, err, "%s: invalid YAML", source)
		}
		if doc == nil {
			continue
		}
		kind := fmt.Sprint(doc["kind"])
		meta, _ := doc["metadata"].(map[string]any)
		name := fmt.Sprint(meta["name"])
		labels := asStringMap(meta["labels"])
		switch kind {
		case "ConfigMap":
			ann := asStringMap(meta["annotations"])
			if ann["rolloutlab.io/flags"] == "true" {
				for k, v := range asStringMap(doc["data"]) {
					flags[k] = v
				}
			}
			continue
		case "Deployment", "StatefulSet", "Job":
		default:
			continue
		}
		spec, _ := doc["spec"].(map[string]any)
		tmpl, _ := spec["template"].(map[string]any)
		pod, _ := tmpl["spec"].(map[string]any)
		bad := func(f string, a ...any) {
			hostile = append(hostile, fmt.Sprintf("%s/%s: ", kind, name)+fmt.Sprintf(f, a...))
		}
		for _, k := range []string{"hostNetwork", "hostPID", "hostIPC"} {
			if fmt.Sprint(pod[k]) == "true" {
				bad("%s", k)
			}
		}
		emptyDirs := map[string]bool{}
		if vols, ok := pod["volumes"].([]any); ok {
			for _, v := range vols {
				if m, ok := v.(map[string]any); ok {
					if _, ok := m["hostPath"]; ok {
						bad("hostPath volume")
					}
					if _, ok := m["emptyDir"]; ok {
						emptyDirs[fmt.Sprint(m["name"])] = true
					}
				}
			}
		}
		ts := TopoService{Name: name, Replicas: 1, MaxSurge: 1, Owner: labels["rolloutlab.io/owner"], Source: source, Kind: labels["rolloutlab.io/kind"],
			Protocol: labels["rolloutlab.io/protocol"]}
		if !validProtocol(ts.Protocol) {
			bad("protocol %q must be http or grpc", ts.Protocol)
		}
		if kind == "Job" {
			ts.Kind, ts.Role = "job", "job"
		}
		if r, ok := spec["replicas"].(int); ok {
			ts.Replicas = r
		}
		if st, ok := spec["strategy"].(map[string]any); ok {
			if ru, ok := st["rollingUpdate"].(map[string]any); ok {
				ts.MaxSurge = intOrPercent(ru["maxSurge"], ts.Replicas, 1)
				ts.MaxUnavailable = intOrPercent(ru["maxUnavailable"], ts.Replicas, 0)
			}
			if fmt.Sprint(st["type"]) == "Recreate" {
				ts.MaxSurge, ts.MaxUnavailable = 0, ts.Replicas
			}
		}
		if cs, ok := pod["containers"].([]any); ok && len(cs) > 0 {
			c, _ := cs[0].(map[string]any)
			ts.Image = fmt.Sprint(c["image"])
			declared := labelPaths(labels["rolloutlab.io/writable-paths"])
			if vms, ok := c["volumeMounts"].([]any); ok {
				for _, vm := range vms {
					if m, ok := vm.(map[string]any); ok && emptyDirs[fmt.Sprint(m["name"])] && fmt.Sprint(m["readOnly"]) != "true" {
						declared = append(declared, fmt.Sprint(m["mountPath"]))
					}
				}
			}
			ts.Writable = writablePaths(declared, bad)
			if sc, ok := c["securityContext"].(map[string]any); ok {
				if fmt.Sprint(sc["privileged"]) == "true" {
					bad("privileged container")
				}
				if fmt.Sprint(sc["allowPrivilegeEscalation"]) == "true" {
					bad("allowPrivilegeEscalation")
				}
			}
			if rp, ok := c["readinessProbe"].(map[string]any); ok {
				if g, ok := rp["grpc"].(map[string]any); ok {
					ts.Protocol = "grpc"
					if p, ok := g["port"].(int); ok {
						ts.Port = p
					}
				}
				if hg, ok := rp["httpGet"].(map[string]any); ok {
					if p, ok := hg["path"].(string); ok {
						ts.Health = p
						if !ValidHealthPath(p) {
							bad("readinessProbe path %q must be an absolute path on the service (no host, scheme or '@')", p)
						}
					}
					if p, ok := hg["port"].(int); ok {
						ts.Port = p
					}
				}
			}
			ts.Env = map[string]string{}
			if env, ok := c["env"].([]any); ok {
				for _, e := range env {
					if m, ok := e.(map[string]any); ok {
						ts.Env[fmt.Sprint(m["name"])] = fmt.Sprint(m["value"])
					}
				}
			}
		}
		ts.Role = roleOf(ts.Image, labels["rolloutlab.io/role"])
		if kind == "Job" {
			ts.Role = "job"
		}
		if ts.Kind == "" {
			ts.Kind = "http"
		}
		if ts.Owner == "" {
			ts.Owner = "UNKNOWN"
		}
		out = append(out, ts)
	}
	if len(flags) > 0 {
		for i := range out {
			out[i].Flags = flags
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(hostile) > 0 {
		return out, &HostileError{Findings: hostile}
	}
	return out, nil
}

func intOrPercent(v any, replicas, def int) int {
	switch t := v.(type) {
	case int:
		return t
	case string:
		if strings.HasSuffix(t, "%") {
			p, err := strconv.Atoi(strings.TrimSuffix(t, "%"))
			if err == nil {
				n := replicas * p / 100
				if n == 0 && p > 0 && def > 0 {
					n = 1
				}
				return n
			}
		}
		if n, err := strconv.Atoi(t); err == nil {
			return n
		}
	}
	return def
}
