package lab

import (
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

func exampleManifest(t *testing.T, dir string) (Manifest, []string) {
	t.Helper()
	reg, err := releases.LoadDir("../../examples/" + dir)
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
	m, notes, err := Build("lab-test-1", reg.Project.ID, inv, imgs, 600)
	if err != nil {
		t.Fatal(err)
	}
	return m, notes
}

// RL-FR-11, RL-FR-12, RL-FR-16: the Go reference project builds a lab manifest with old and new
// templates of the API and the RabbitMQ worker, a RabbitMQ broker the lab drives, and broker and
// database URLs rewritten to lab-only credentials; nothing is left unmodelled.
func TestGoReferenceAppManifest(t *testing.T) {
	m, notes := exampleManifest(t, "warehouse-go")
	if len(Unmodeled(notes)) != 0 {
		t.Fatalf("unmodelled components: %v", notes)
	}
	byName := map[string]ContainerDecl{}
	for _, c := range m.Containers {
		byName[c.Name] = c
	}
	for _, n := range []string{DBHost, "queue", "api-old", "api-new", "worker-old", "worker-new"} {
		if _, ok := byName[n]; !ok {
			t.Fatalf("container %s missing: %+v", n, m.Containers)
		}
	}
	if byName["queue"].Engine != EngineRabbitMQ {
		t.Fatalf("broker engine %q", byName["queue"].Engine)
	}
	w := byName["worker-new"]
	if w.Role != "worker" || w.Env["DATABASE_URL"] != DSN() || strings.Contains(w.Env["AMQP_URL"], "app-lab-only") || !strings.Contains(w.Env["AMQP_URL"], LabSecretValue+"@queue:5672") {
		t.Fatalf("worker template: %+v", w)
	}
}

// RL-FR-11, RL-FR-12: the NestJS reference project builds the same manifest shape as the FastAPI one.
func TestNestJSReferenceAppManifest(t *testing.T) {
	m, notes := exampleManifest(t, "warehouse-nestjs")
	if len(Unmodeled(notes)) != 0 || len(m.Containers) != 3 {
		t.Fatalf("manifest %+v notes %v", m.Containers, notes)
	}
	for _, c := range m.Containers {
		if c.Name == "api-old" && (c.Port != 8000 || c.Health != "/healthz" || c.Env["DATABASE_URL"] != DSN()) {
			t.Fatalf("api template: %+v", c)
		}
	}
}
