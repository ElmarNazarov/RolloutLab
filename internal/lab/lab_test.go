package lab

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

const fakeDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"

func warehouseManifest(t *testing.T) Manifest {
	t.Helper()
	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := inventory.Build(reg, reg.Releases["release.yaml"], inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		imgs[im.Image] = fakeDigest
	}
	m, _, err := Build("lab-test-1", "demo-order", inv, imgs, 600)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// RL-FR-11: manifests are built by the control plane with lab-only credentials.
func TestBuildManifest(t *testing.T) {
	m := warehouseManifest(t)
	if !m.Network.Internal || len(m.Containers) != 3 {
		t.Fatalf("%+v", m)
	}
	var api ContainerDecl
	for _, c := range m.Containers {
		if c.Name == "api-new" {
			api = c
		}
		if c.Name == DBHost && c.Env["POSTGRES_PASSWORD"] != LabSecretValue {
			t.Fatal("repository password reused")
		}
	}
	if api.Env["DATABASE_URL"] != DSN() || strings.Contains(api.Env["DATABASE_URL"], "app-lab-only") {
		t.Fatalf("env not rewritten: %v", api.Env)
	}
}

// RL-T-10: the launcher refuses anything outside the validated contract.
func TestManifestRejections(t *testing.T) {
	base := warehouseManifest(t)
	cases := map[string]func(m *Manifest){
		"egress":        func(m *Manifest) { m.Network.Internal = false },
		"mutable image": func(m *Manifest) { m.Containers[0].Image = "postgres:latest" },
		"bad name":      func(m *Manifest) { m.Containers[0].Name = "../x" },
		"credential":    func(m *Manifest) { m.Containers[1].Env = map[string]string{"AWS_SECRET_ACCESS_KEY": "AKIA..."} },
		"duplicate":     func(m *Manifest) { m.Containers[1].Name = m.Containers[0].Name },
		"role":          func(m *Manifest) { m.Containers[0].Role = "host" },
		"no service":    func(m *Manifest) { m.Containers[1].Service = "" },
	}
	for name, mut := range cases {
		m := base
		m.Containers = append([]ContainerDecl(nil), base.Containers...)
		mut(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRewriteEnvDropsExternal(t *testing.T) {
	env, dropped := rewriteEnv(map[string]string{"PAYMENTS_URL": "https://payments.example.com", "MODE": "x", "DB_PASSWORD": "real"}, map[string]string{})
	if env["MODE"] != "x" || env["DB_PASSWORD"] != LabSecretValue || len(dropped) != 1 {
		t.Fatalf("%v %v", env, dropped)
	}
}

func TestKubeContextGuard(t *testing.T) {
	for _, bad := range []string{"prod", "kind-prod", "arn:aws:eks:x", "kind-rolloutlab;rm"} {
		if ValidateKubeContext(bad, "") == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	if ValidateKubeContext("kind-rolloutlab", "https://10.0.0.1:6443") == nil {
		t.Fatal("remote API accepted")
	}
	if err := ValidateKubeContext("kind-rolloutlab-ci", "https://127.0.0.1:41000"); err != nil {
		t.Fatal(err)
	}
}

func TestKubeObjects(t *testing.T) {
	objs, err := KubeObjects(warehouseManifest(t), map[string]int{"api-old": 2, "api-new": 1})
	if err != nil {
		t.Fatal(err)
	}
	y, err := KubeYAML(objs)
	if err != nil {
		t.Fatal(err)
	}
	s := string(y)
	for _, want := range []string{"kind: NetworkPolicy", "name: api-old-1", "name: api-new-0", "automountServiceAccountToken: false", "allowPrivilegeEscalation: false"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(s, "hostPath") || strings.Contains(s, "privileged: true") {
		t.Fatal("unsafe object")
	}
}

// Integration: requires a Docker socket (ROLLOUTLAB_TEST_DOCKER=1) and the postgres image.
func TestDockerLabLifecycle(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run")
	}
	rt, err := NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	img, err := rt.C.ImageInspect(ctx, "postgres:17.6-bookworm")
	if err != nil {
		t.Skip("postgres image not present: ", err)
	}
	m := Manifest{APIVersion: ManifestVersion, LabID: "it-" + time.Now().Format("150405.000"), Project: "test", LeaseSeconds: 60}
	m.LabID = strings.ReplaceAll(m.LabID, ".", "")
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: DBHost, Image: img.ID, Role: "database", Port: 5432,
		Env: map[string]string{"POSTGRES_USER": DBUser, "POSTGRES_PASSWORD": LabSecretValue, "POSTGRES_DB": DBName}}}
	l, err := rt.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Down(context.Background(), l) }()
	db := l.ByRole("database")
	r, err := rt.Exec(ctx, l, db, []string{"psql", "-U", DBUser, "-d", DBName, "-v", "ON_ERROR_STOP=1", "-tA", "-f", "-"}, []byte("select 40+2;\n"))
	if err != nil || r.ExitCode != 0 || strings.TrimSpace(string(r.Stdout)) != "42" {
		t.Fatalf("exec: %v %+v %s", err, r, r.Stderr)
	}
	// Egress must be impossible from inside the lab.
	r, _ = rt.Exec(ctx, l, db, []string{"getent", "hosts", "example.com"}, nil)
	if r != nil && r.ExitCode == 0 {
		t.Fatal("lab resolved an external name: egress not isolated")
	}
	reaped, err := rt.Reap(ctx, time.Now().Add(2*time.Hour), func(id string) bool { return id != l.ID })
	if err != nil || len(reaped) != 1 || reaped[0] != l.ID {
		t.Fatalf("reap: %v %v", reaped, err)
	}
	if cs, _ := rt.C.ContainerList(ctx, LabelLab+"="+l.ID); len(cs) != 0 {
		t.Fatal("containers left after reap")
	}
}

// RL-FR-11: the writable paths a topology declares reach the lab manifest of every instance of
// that service (old and new) and of out-of-scope services.
func TestBuildManifestCarriesWritablePaths(t *testing.T) {
	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := inventory.Build(reg, reg.Releases["release.yaml"], inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	inv.Services[0].Writable = []string{"/app/cache"}
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		imgs[im.Image] = fakeDigest
	}
	m, _, err := Build("lab-test-1", "demo-order", inv, imgs, 600)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range m.Containers {
		if c.Service == inv.Services[0].Name {
			if !slices.Contains(c.Tmpfs, "/app/cache") || !slices.Contains(c.Tmpfs, "/tmp") {
				t.Fatalf("%s tmpfs: %v", c.Name, c.Tmpfs)
			}
			n++
		}
	}
	if n == 0 {
		t.Fatal("no container of the service")
	}
}

// RL-NFR-12: the credential scrubber also looks inside values: JVM-style option strings
// (-Dpassword=...), JSON documents whose keys name a credential, and opaque high-entropy tokens
// under harmless keys are dropped; ordinary configuration (ids, hex digests, UUIDs) survives.
func TestRewriteEnvDropsEmbeddedCredentials(t *testing.T) {
	in := map[string]string{
		"JAVA_OPTS":      "-Xmx512m -Dpassword=hunter2 -Dfile.encoding=UTF-8",
		"JAVA_TOOL_OPTS": "-Ddb.pwd=hunter2",
		"APP_CONFIG":     `{"db":{"host":"db","password":"hunter2"},"mode":"x"}`,
		"SETTINGS":       `{"upstream":{"apiKey":"abc"}}`,
		"OPAQUE":         "Zm9vYmFyQmF6UXV4MTIzNDU2Nzg5MEFiQ2RFZkdo",
		"GIT_SHA":        "3f786850e387550fdab836ed7e6dc881de23001b",
		"REQUEST_ID":     "4b7e2a1e-8c4f-4f61-9a55-1f2d3c4b5a69",
		"FEATURE_JSON":   `{"newReader":true,"limit":5}`,
		"LOG_LEVEL":      "info",
		"JAVA_SAFE_OPTS": "-Xmx256m -Dfile.encoding=UTF-8",
	}
	env, dropped := rewriteEnv(in, map[string]string{})
	for _, k := range []string{"JAVA_OPTS", "JAVA_TOOL_OPTS", "APP_CONFIG", "SETTINGS", "OPAQUE"} {
		if _, ok := env[k]; ok || !slices.Contains(dropped, k) {
			t.Errorf("%s survived the scrubber: %q", k, env[k])
		}
	}
	for _, k := range []string{"GIT_SHA", "REQUEST_ID", "FEATURE_JSON", "LOG_LEVEL", "JAVA_SAFE_OPTS"} {
		if env[k] != in[k] {
			t.Errorf("%s was changed or dropped: %q", k, env[k])
		}
	}
}
