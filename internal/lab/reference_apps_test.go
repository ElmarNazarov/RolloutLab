package lab

import (
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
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
	if w.Port == 0 || w.Health != "/healthz" {
		t.Fatalf("the worker must declare a readiness endpoint the lab can probe: %+v", w)
	}
	if w.Role != "worker" || w.Env["DATABASE_URL"] != DSN() || strings.Contains(w.Env["AMQP_URL"], "app-lab-only") || !strings.Contains(w.Env["AMQP_URL"], LabSecretValue+"@queue:5672") {
		t.Fatalf("worker template: %+v", w)
	}
}

// RL-FR-11, RL-FR-12, RL-FR-16: the Go Kafka variant builds old and new templates of the API and the
// Kafka worker next to an apache/kafka broker the lab drives (compose-pg-kafka); the worker reaches
// the broker by its in-lab alias and gets the lab DSN; nothing is left unmodelled.
func TestGoKafkaReferenceAppManifest(t *testing.T) {
	m, notes := exampleManifest(t, "warehouse-go-kafka")
	if len(Unmodeled(notes)) != 0 {
		t.Fatalf("unmodelled components: %v", notes)
	}
	byName := map[string]ContainerDecl{}
	for _, c := range m.Containers {
		byName[c.Name] = c
	}
	for _, n := range []string{DBHost, "kafka", "api-old", "api-new", "worker-old", "worker-new"} {
		if _, ok := byName[n]; !ok {
			t.Fatalf("container %s missing: %+v", n, m.Containers)
		}
	}
	if k := byName["kafka"]; k.Engine != EngineKafka || k.Port != KafkaPort {
		t.Fatalf("broker: %+v", k)
	}
	for _, n := range []string{"worker-old", "worker-new"} {
		w := byName[n]
		if w.Role != "worker" || w.Port != 8081 || w.Health != "/healthz" || w.Env["DATABASE_URL"] != DSN() || w.Env["KAFKA_BROKERS"] != "kafka:9092" {
			t.Fatalf("worker template: %+v", w)
		}
	}
}

// RL-FR-11, RL-FR-12, RL-FR-16: the NestJS worker project builds old and new templates of the API
// and the NestJS worker (readiness on its declared port) next to a RabbitMQ broker the lab drives,
// with broker and database URLs rewritten to lab-only credentials.
func TestNestJSWorkerReferenceAppManifest(t *testing.T) {
	m, notes := exampleManifest(t, "warehouse-nestjs-worker")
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
	for _, n := range []string{"worker-old", "worker-new"} {
		w := byName[n]
		if w.Role != "worker" || w.Port != 8081 || w.Health != "/healthz" || w.Env["DATABASE_URL"] != DSN() || strings.Contains(w.Env["AMQP_URL"], "app-lab-only") || !strings.Contains(w.Env["AMQP_URL"], LabSecretValue+"@queue:5672") {
			t.Fatalf("worker template: %+v", w)
		}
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

// RL-FR-11: every replica under test is probed for readiness over HTTP, so an in-scope service or
// worker without a declared port is refused when the manifest is built (UNSUPPORTED, naming the
// label to add) instead of failing as "did not become healthy" after the probe deadline.
func TestBuildRejectsPortlessReplica(t *testing.T) {
	reg, err := releases.LoadDir("../../examples/warehouse-go")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := inventory.Build(reg, reg.Releases["release.yaml"], inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range inv.Services {
		if inv.Services[i].Name == "worker" {
			inv.Services[i].Port, inv.Services[i].Health = 0, ""
		}
	}
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		imgs[im.Image] = fakeDigest
	}
	_, _, err = Build("lab-test-1", reg.Project.ID, inv, imgs, 600)
	if domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "worker") || !strings.Contains(err.Error(), "rolloutlab.io/port") {
		t.Fatalf("portless worker: %v", err)
	}
}
