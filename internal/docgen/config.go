package docgen

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

type envDoc struct {
	Area, Default, Meaning string
}

var envAreas = []string{"Data and storage", "Lab runtime", "Kubernetes lab (worker.labMode kube)", "Server, CLI and operator", "Point-in-time recovery (rolloutlab-walarchive)", "Benchmarks"}

func s3Docs(area, prefix, what string) map[string]envDoc {
	return map[string]envDoc{
		prefix + "ENDPOINT":        {area, "", "S3-compatible endpoint of the " + what + ", `host[:port]` or `http(s)://host[:port]`. Setting it selects the object store; empty keeps the default."},
		prefix + "BUCKET":          {area, "", "Bucket of the " + what + "."},
		prefix + "REGION":          {area, "", "Region of the " + what + "."},
		prefix + "KEY_PREFIX":      {area, "", "Key prefix inside the bucket (a trailing `/` is added)."},
		prefix + "ACCESS_KEY":      {area, "", "Access key; required with " + prefix + "ENDPOINT unless " + prefix + "ACCESS_KEY_FILE is set."},
		prefix + "ACCESS_KEY_FILE": {area, "", "File with the access key (mounted secret); preferred over " + prefix + "ACCESS_KEY. A named but unreadable file is an error."},
		prefix + "SECRET_KEY":      {area, "", "Secret key; required with " + prefix + "ENDPOINT unless " + prefix + "SECRET_KEY_FILE is set."},
		prefix + "SECRET_KEY_FILE": {area, "", "File with the secret key (mounted secret); preferred over " + prefix + "SECRET_KEY."},
		prefix + "CREATE_BUCKET":   {area, "", "`1`: create the bucket when it does not exist."},
	}
}

// envDocs describes every environment variable the code reads. The configuration test fails when
// the code reads a variable that is missing here, or when an entry is no longer read.
var envDocs = func() map[string]envDoc {
	const data, lab, kube, srv, pitr, bench = "Data and storage", "Lab runtime", "Kubernetes lab (worker.labMode kube)", "Server, CLI and operator", "Point-in-time recovery (rolloutlab-walarchive)", "Benchmarks"
	m := map[string]envDoc{
		"ROLLOUTLAB_HOME":                         {data, "~/.rolloutlab (image: /var/lib/rolloutlab)", "Local data directory: file-backed metadata (personal mode), file CAS, bundle signing key, installed plugins. `--data-dir` overrides it."},
		"ROLLOUTLAB_DATABASE_URL":                 {data, "", "PostgreSQL DSN of the metadata store (team profile). Empty: the file-backed store in the data directory."},
		"ROLLOUTLAB_DATABASE_URL_FILE":            {data, "", "File with the PostgreSQL DSN (mounted secret), read when ROLLOUTLAB_DATABASE_URL is empty. A named file that cannot be read or is empty stops start-up."},
		"ROLLOUTLAB_REGISTRY_ROOTS":               {data, "", "Directories projects may import registries from, separated by the OS path-list separator. `serve --registry-root` overrides it."},
		"ROLLOUTLAB_TRUSTED_KEYS":                 {data, "", "Extra bundle signing keys trusted by `inspect`, `replay` and `gate --bundle`, comma-separated `ed25519:<64 hex>` fingerprints or base64 ed25519 public keys. The local signing key is always trusted."},
		"ROLLOUTLAB_MAX_SOURCE_FILE_BYTES":        {data, "67108864 (64 MiB)", "Analysis hard cap per source file; a positive integer. Read only from the server environment."},
		"ROLLOUTLAB_MAX_SOURCE_TREE_BYTES":        {data, "268435456 (256 MiB)", "Analysis cap per source tree; a positive integer."},
		"ROLLOUTLAB_MAX_SOURCE_RELEASE_BYTES":     {data, "134217728 (128 MiB)", "Analysed source bytes of one release; a positive integer."},
		"ROLLOUTLAB_MAX_QUEUED_PER_PROJECT":       {data, "20", "Campaigns of one project that may wait for a worker, 1 to 500; beyond it submissions get HTTP 429 `RESOURCE_LIMIT`."},
		"ROLLOUTLAB_MAX_QUEUED_GLOBAL":            {data, "200", "Campaigns of all projects together that may wait for a worker, 1 to 10000; beyond it every submission is shed with HTTP 503 `RESOURCE_LIMIT` (scope server) and Retry-After (Helm `loadShedding.maxQueuedGlobal`)."},
		"ROLLOUTLAB_MAX_INFLIGHT_REQUESTS":        {srv, "256", "Requests one API process serves at the same time, 1 to 65536 (API, /mcp, webhooks); beyond it a request gets HTTP 503 `RESOURCE_LIMIT` (reason server_busy) with Retry-After at once. /healthz and SSE event streams (`Accept: text/event-stream`, not `?format=json`) are exempt (Helm `loadShedding.maxInFlightRequests`)."},
		"ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS": {srv, "120", "Seconds an admitted request may take to send its body, 1 to 3600; a slower body read fails and frees its in-flight slot, so clients trickling bodies cannot shed everyone else. Raise it for large bundle imports over slow links. Requests without a body and SSE streams are not affected (Helm `loadShedding.requestBodyTimeoutSeconds`)."},
		"ROLLOUTLAB_NO_LAB":                       {lab, "", "`1`: model-only, never use a container runtime (same as `--no-lab`); campaigns end `MODEL_ONLY` at best."},
		"ROLLOUTLAB_LAB_MODE":                     {lab, "docker", "Lab runtime: `docker` (the local Docker engine) or `kube` (the worker pod's own cluster)."},
		"ROLLOUTLAB_LAB_RUNTIME":                  {lab, "", "Installed runtime-adapter plugin for this worker, `name@version/kind@sha256:<digest>`. Exclusive with ROLLOUTLAB_LAB_MODE=kube. Empty: DOCKER_HOST."},
		"ROLLOUTLAB_PLANNER":                      {lab, "next to the executable, ./bin, then PATH", "Path of the `rolloutlab-planner` binary."},
		"ROLLOUTLAB_LABPROXY":                     {lab, "rolloutlab-labproxy next to the executable", "Lab delay proxy binary the worker builds its proxy image from (proxy latency and stall faults)."},
		"ROLLOUTLAB_SELF_CONTAINER":               {lab, "detected inside Docker", "Container id of the worker itself, so it can join the internal lab networks."},
		"DOCKER_HOST":                             {lab, "unix:///var/run/docker.sock", "Docker Engine of the Docker lab: the local `unix://` socket (personal profile only) or `tcp://host:2376` of a dedicated lab host with mutual TLS. Plain tcp is refused in every profile."},
		"DOCKER_TLS_VERIFY":                       {lab, "", "`1` (any value but empty, `0` or `false`): verify the lab engine's certificate; required with a `tcp://` DOCKER_HOST."},
		"DOCKER_CERT_PATH":                        {lab, "", "Directory with `ca.pem` (lab CA), `cert.pem` and `key.pem` (the worker's client certificate) for the mTLS lab engine."},
		"ROLLOUTLAB_LAB_TLS_CA_FILE":              {lab, "DOCKER_CERT_PATH/ca.pem", "CA file that verifies the lab engine's certificate (mounted secret); overrides DOCKER_CERT_PATH."},
		"ROLLOUTLAB_LAB_TLS_CERT_FILE":            {lab, "DOCKER_CERT_PATH/cert.pem", "Client certificate the worker presents to the lab engine."},
		"ROLLOUTLAB_LAB_TLS_KEY_FILE":             {lab, "DOCKER_CERT_PATH/key.pem", "Private key of the worker's client certificate (mounted secret, never logged)."},
		"ROLLOUTLAB_PROFILE":                      {lab, "personal", "Deployment profile: `personal` or `team`. The team profile refuses any local Docker socket (configured, default or mounted) and runtime-plugin sockets; serve and worker exit 4 (`UNSUPPORTED`) and doctor fails its lab-transport check (docs/guides/lab-host.md)."},
		"ROLLOUTLAB_KUBE_WORKER_NAMESPACE":        {kube, "the pod's namespace", "Namespace of the worker pod."},
		"ROLLOUTLAB_KUBE_WORKER_LABELS":           {kube, "app.kubernetes.io/name=rolloutlab-worker", "Labels of the worker pods, `k=v,...`."},
		"ROLLOUTLAB_KUBE_NODE_SELECTOR":           {kube, "", "Labels of the dedicated lab nodes, `k=v,...`; lab pods run only there (Helm `worker.kube.labNodeSelector`)."},
		"ROLLOUTLAB_KUBE_NODE_TOLERATIONS":        {kube, "", "Tolerations of every lab pod, comma-separated `key=value:Effect` or `key:Effect`; a key is required (Helm `worker.kube.labTolerations`)."},
		"ROLLOUTLAB_KUBE_REQUIRE_DEDICATED_NODES": {kube, "false", "`true`: refuse every lab unless the lab nodes are tainted for the lab only and one is Ready; needs the node selector and tolerations."},
		"ROLLOUTLAB_KUBE_RUNNER_ROLE":             {kube, "", "Role bound to the lab runner inside each lab namespace."},
		"ROLLOUTLAB_KUBE_RUNNER_SERVICE_ACCOUNT":  {kube, "", "Service account of the lab runner, `namespace/name`; required with ROLLOUTLAB_KUBE_RUNNER_ROLE."},
		"ROLLOUTLAB_KUBE_PROXY_IMAGE":             {kube, "", "Delay proxy image of kube labs; empty makes proxy faults `UNSUPPORTED`."},
		"ROLLOUTLAB_KUBE_PROXY_COMMAND":           {kube, "the image's default proxy path", "Absolute path of the proxy binary in ROLLOUTLAB_KUBE_PROXY_IMAGE."},
		"ROLLOUTLAB_KUBE_IMAGE_USERS":             {kube, "999:999 for infrastructure images", "Numeric user per infrastructure image, `image=uid:gid,...`; the uid must be non-zero."},
		"ROLLOUTLAB_KUBE_PULL_POLICY":             {kube, "", "Image pull policy of lab pods, `Never` or `IfNotPresent` (Helm default `Never`)."},
		"KUBECONFIG":                              {kube, "~/.kube/config", "Kubeconfig of the local kind lab cluster (context `kind-rolloutlab[-name]` with a loopback API server only)."},
		"KUBERNETES_SERVICE_HOST":                 {kube, "set by Kubernetes", "In-cluster API server host; the operator uses only the in-cluster address."},
		"KUBERNETES_SERVICE_PORT":                 {kube, "set by Kubernetes", "In-cluster API server port."},
		"ROLLOUTLAB_SERVER":                       {srv, "", "Default of `--server` (remote mode of status, matrix, gate, recover-check, recovery-trials, report, cancel, export and token); for the operator, the API URL (required)."},
		"ROLLOUTLAB_TOKEN":                        {srv, "", "API token of the remote CLI when neither `--token-file` nor ROLLOUTLAB_TOKEN_FILE is given (`--token` is deprecated: the process list shows it)."},
		"ROLLOUTLAB_TOKEN_FILE":                   {srv, "", "File with the API token: the remote CLI's default of `--token-file` (preferred over ROLLOUTLAB_TOKEN), and for the operator the project service token (read, start scopes; required). A named file that cannot be read or is empty is an error."},
		"ROLLOUTLAB_SIGNING_KEY_FILE":             {data, "", "Bundle signing key (hex ed25519 seed) mounted by a secret manager instead of the data directory's `signing.key`; never created, may be group-readable, never readable by other users. `keys rotate` refuses with it."},
		"ROLLOUTLAB_SIGNING_RETIRED_KEYS_FILE":    {data, "<data dir>/signing.retired", "Retired signing keys that keep verifying the bundles they signed: lines `<key id> <base64 public key> <RFC 3339 time>`, appended by `keys rotate`."},
		"ROLLOUTLAB_OIDC_ISSUER":                  {srv, "", "OIDC issuer URL; set enables OIDC bearer tokens on the API."},
		"ROLLOUTLAB_OIDC_CLIENT_ID":               {srv, "", "OIDC client id (audience) the API accepts."},
		"ROLLOUTLAB_PITR_SPOOL":                   {pitr, "the system temporary directory", "Local staging directory of `rolloutlab-walarchive`."},
		"ROLLOUTLAB_BENCH_DOCKER_VERSION":         {bench, "", "Docker version recorded in the RolloutBench lab summary (`cmd/rolloutbench-lab`)."},
		"ROLLOUTLAB_BENCH_DOCKER_OS":              {bench, "", "Docker host OS recorded in the summary."},
		"ROLLOUTLAB_BENCH_DOCKER_CPUS":            {bench, "", "Docker CPUs recorded in the summary."},
		"ROLLOUTLAB_BENCH_DOCKER_MEMORY":          {bench, "", "Docker memory in bytes recorded in the summary."},
		"ROLLOUTLAB_BENCH_SETUP_SECONDS":          {bench, "", "Image build and pull time recorded in the summary."},
		"ROLLOUTLAB_BENCH_GIT_COMMIT":             {bench, "", "Commit recorded in the summary."},
	}
	for k, v := range s3Docs(data, "ROLLOUTLAB_CAS_S3_", "team-profile CAS (instead of the file CAS in the data directory)") {
		m[k] = v
	}
	for k, v := range s3Docs(pitr, "ROLLOUTLAB_PITR_S3_", "WAL and base-backup archive") {
		m[k] = v
	}
	return m
}()

var envName = regexp.MustCompile(`^ROLLOUTLAB_[A-Z0-9_]+$`)

// scanEnv returns every environment variable the non-test Go code of cmd/ and internal/ reads, with
// the files that name it: ROLLOUTLAB_* string literals, literal os.Getenv/os.LookupEnv arguments,
// and prefix literals (ending in _) expanded with the suffixes internal/storage appends to them.
func scanEnv(root string) (map[string][]string, error) {
	found := map[string]map[string]bool{}
	prefixes := map[string]map[string]bool{}
	var suffixes []string
	add := func(m map[string]map[string]bool, k, file string) {
		if m[k] == nil {
			m[k] = map[string]bool{}
		}
		m[k][file] = true
	}
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if rel == "internal/docgen" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			storagePkg := strings.HasPrefix(rel, "internal/storage/")
			ast.Inspect(f, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if v, err := strconv.Unquote(x.Value); x.Kind == token.STRING && err == nil && envName.MatchString(v) {
						if strings.HasSuffix(v, "_") {
							add(prefixes, v, rel)
						} else {
							add(found, v, rel)
						}
					}
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && len(x.Args) > 0 {
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "os" && (sel.Sel.Name == "Getenv" || sel.Sel.Name == "LookupEnv") {
							if lit, ok := x.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								v, _ := strconv.Unquote(lit.Value)
								add(found, v, rel)
							}
						}
					}
					// Injected lookups (func parameters named getenv, e.g. lab.EngineConfigFromEnv) count
					// as reads of their literal argument.
					if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "getenv" && len(x.Args) > 0 {
						if lit, ok := x.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							v, _ := strconv.Unquote(lit.Value)
							add(found, v, rel)
						}
					}
					if id, ok := x.Fun.(*ast.Ident); ok && storagePkg && id.Name == "secretFromEnv" && len(x.Args) > 0 {
						if s := prefixSuffix(x.Args[0]); s != "" {
							suffixes = append(suffixes, s+"_FILE")
						}
					}
				case *ast.BinaryExpr:
					if storagePkg {
						if s := prefixSuffix(x); s != "" {
							suffixes = append(suffixes, s)
						}
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for p, files := range prefixes {
		if len(suffixes) == 0 {
			return nil, fmt.Errorf("prefix %s: no suffixes found in internal/storage", p)
		}
		for _, s := range suffixes {
			for f := range files {
				add(found, p+s, f)
			}
		}
	}
	out := map[string][]string{}
	for k, files := range found {
		for f := range files {
			out[k] = append(out[k], f)
		}
		sort.Strings(out[k])
	}
	return out, nil
}

// prefixSuffix returns LIT for the expression prefix + "LIT".
func prefixSuffix(e ast.Expr) string {
	b, ok := e.(*ast.BinaryExpr)
	if !ok || b.Op != token.ADD {
		return ""
	}
	id, ok := b.X.(*ast.Ident)
	lit, ok2 := b.Y.(*ast.BasicLit)
	if !ok || !ok2 || id.Name != "prefix" || lit.Kind != token.STRING {
		return ""
	}
	v, _ := strconv.Unquote(lit.Value)
	return v
}

// envCoverage reports variables read but not documented, and documented but no longer read.
func envCoverage(found map[string][]string) (undocumented, unused []string) {
	for k := range found {
		if _, ok := envDocs[k]; !ok {
			undocumented = append(undocumented, k)
		}
	}
	for k := range envDocs {
		if _, ok := found[k]; !ok {
			unused = append(unused, k)
		}
	}
	sort.Strings(undocumented)
	sort.Strings(unused)
	return undocumented, unused
}

// Config renders the environment variables and the Helm values.
func Config(root string) (string, error) {
	found, err := scanEnv(root)
	if err != nil {
		return "", err
	}
	if undoc, unused := envCoverage(found); len(undoc)+len(unused) > 0 {
		return "", fmt.Errorf("internal/docgen envDocs is out of date: read but undocumented %v, documented but not read %v", undoc, unused)
	}
	var b strings.Builder
	b.WriteString(header("the environment lookups of cmd/ and internal/ and deploy/helm/rolloutlab/values.yaml"))
	b.WriteString("# Configuration reference\n\n")
	b.WriteString("RolloutLab reads its configuration from flags (see the [CLI reference](cli.md)) and from the\n")
	b.WriteString("environment variables below, never from imported projects or bundles. The Helm chart sets them\n")
	b.WriteString("from its values. Webhook integrations name the variable that holds their secret themselves\n")
	b.WriteString("(`secretEnv` of the integration, `ROLLOUTLAB_WEBHOOK_SECRET_<NAME>`); those names are chosen by the operator\n")
	b.WriteString("and not listed here. For each such NAME the server reads, on every delivery, `NAME_FILE` (mounted secret,\n")
	b.WriteString("preferred) or `NAME`; during a rotation also `NAME_PREVIOUS_FILE` or `NAME_PREVIOUS`, accepted until\n")
	b.WriteString("`NAME_PREVIOUS_UNTIL` (RFC 3339, at most 30 days ahead; required with a previous secret). Outgoing\n")
	b.WriteString("notifications are signed with the current secret ([secrets guide](../guides/secrets.md)).\n\n")
	b.WriteString("## Environment variables\n\n")
	for _, area := range envAreas {
		var names []string
		for k, d := range envDocs {
			if d.Area == area {
				names = append(names, k)
			}
		}
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		fmt.Fprintf(&b, "### %s\n\n| Variable | Default | Meaning | Read in |\n|---|---|---|---|\n", area)
		for _, k := range names {
			d := envDocs[k]
			var files []string
			for _, f := range found[k] {
				files = append(files, "`"+f+"`")
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", k, code(d.Default), cell(d.Meaning), strings.Join(files, ", "))
		}
		b.WriteString("\n")
	}
	values, err := os.ReadFile(filepath.Join(root, "deploy/helm/rolloutlab/values.yaml"))
	if err != nil {
		return "", err
	}
	helm, err := HelmValues(values)
	if err != nil {
		return "", err
	}
	b.WriteString("## Helm values\n\n")
	b.WriteString("Defaults of [`deploy/helm/rolloutlab/values.yaml`](../../deploy/helm/rolloutlab/values.yaml), with the\n")
	b.WriteString("chart's own comments. Install and upgrade steps are in [Deployment](../guides/deployment.md).\n\n")
	b.WriteString(helm)
	return strings.TrimRight(b.String(), "\n") + "\n", nil
}

// HelmValues renders every value of a Helm values file with its default and comment.
func HelmValues(src []byte) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return "", err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return "", fmt.Errorf("values.yaml is not a mapping")
	}
	var rows []string
	var walk func(prefix string, m *yaml.Node)
	walk = func(prefix string, m *yaml.Node) {
		for i := 0; i+1 < len(m.Content); i += 2 {
			k, v := m.Content[i], m.Content[i+1]
			path := k.Value
			if prefix != "" {
				path = prefix + "." + k.Value
			}
			comment := comments(k.HeadComment, k.LineComment, v.LineComment)
			if v.Kind == yaml.MappingNode && len(v.Content) > 0 {
				if comment != "" {
					rows = append(rows, fmt.Sprintf("| `%s` | — | %s |", path, cell(comment)))
				}
				walk(path, v)
				continue
			}
			rows = append(rows, fmt.Sprintf("| `%s` | %s | %s |", path, code(render(v)), cell(comment)))
		}
	}
	walk("", doc.Content[0])
	return "| Value | Default | Description |\n|---|---|---|\n" + strings.Join(rows, "\n") + "\n", nil
}

func comments(parts ...string) string {
	var lines []string
	for _, p := range parts {
		for _, l := range strings.Split(p, "\n") {
			l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "#"))
			if l != "" {
				lines = append(lines, l)
			}
		}
	}
	return strings.Join(lines, " ")
}

func render(v *yaml.Node) string {
	switch v.Kind {
	case yaml.ScalarNode:
		if v.Tag == "!!str" && v.Value == "" {
			return `""`
		}
		return v.Value
	case yaml.SequenceNode:
		var parts []string
		for _, c := range v.Content {
			parts = append(parts, render(c))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case yaml.MappingNode:
		var parts []string
		for i := 0; i+1 < len(v.Content); i += 2 {
			parts = append(parts, v.Content[i].Value+": "+render(v.Content[i+1]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return ""
}
