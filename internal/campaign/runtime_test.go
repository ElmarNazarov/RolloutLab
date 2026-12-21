package campaign

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RL-FR-16: compose-pg-kafka is a lab runtime: a full campaign naming it is accepted (it runs the
// topology's apache/kafka broker), unlike profiles without a lab implementation.
func TestKafkaProfileIsLabRuntime(t *testing.T) {
	if !slices.Contains(LabRuntimes, "compose-pg-kafka") {
		t.Fatalf("runtimes %v", LabRuntimes)
	}
	e := bareEngine(t)
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "release.yaml")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "runtime: compose-pg", "runtime: compose-pg-kafka", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	pol := filepath.Join(dir, "policies", "test-only-v1.yaml")
	pb, err := os.ReadFile(pol)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pol, []byte(strings.Replace(string(pb), "runtimes: [compose-pg]", "runtimes: [compose-pg, compose-pg-kafka]", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	rel, err := e.ImportRelease(context.Background(), testProject, dir, "release.yaml", "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := e.Start(context.Background(), testProject, rel.ID, Options{}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if c.Verdict == domain.VerdictUnsupported {
		t.Fatalf("compose-pg-kafka must not be UNSUPPORTED: state %s verdict %s", c.State, c.Verdict)
	}
}
