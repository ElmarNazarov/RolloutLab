package rehearsal

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-35: the kind fault rehearsal (deploy/kind/rehearsal-faults copied over the warehouse example
// by scripts/dev/kind-e2e.sh) resolves without missing inputs, puts an apache/kafka broker and
// Memcached into the lab, and on the kube lab fronts every API replica with a delay proxy pod for its
// delay and stall faults, without UNKNOWN notes.
func TestKindFaultRehearsalOverlay(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	overlay := "../../deploy/kind/rehearsal-faults"
	err := fs.WalkDir(os.DirFS(overlay), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(filepath.Join(overlay, p))
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, p), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	pins := releases.Lock{Images: map[string]string{}, Volumes: map[string][]releases.PinnedVolume{}}
	for i, ref := range []string{"api-v1", "api-v2", "postgres-17", "kafka-3", "memcached-1"} {
		pins.Images[ref] = "sha256:" + strings.Repeat(string(rune('1'+i)), 64)
		pins.Volumes[ref] = []releases.PinnedVolume{}
	}
	if err := releases.WriteLock(dir, pins); err != nil {
		t.Fatal(err)
	}
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	if _, missing, err := releases.Resolve(spec, reg); err != nil || len(missing) != 0 {
		t.Fatalf("resolve: %v missing %+v", err, missing)
	}
	inv, err := inventory.Build(reg, spec, inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	imgs := map[string]string{}
	for _, im := range reg.Images {
		imgs[im.Image] = im.Digest
	}
	env, _, notes, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: &lab.KubeRuntime{}, Images: imgs, LeaseSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range notes {
		if strings.HasPrefix(n, lab.UnknownNotePrefix) {
			t.Fatalf("UNKNOWN note: %s", n)
		}
	}
	engines := map[string]bool{}
	for _, c := range env.Manifest.Containers {
		engines[c.Engine] = true
		if c.LatencyProxy != (c.Service == "api") {
			t.Fatalf("%s: latencyProxy %v", c.Name, c.LatencyProxy)
		}
		if !c.ImageVolumesPinned {
			t.Fatalf("%s: volumes not recorded", c.Name)
		}
	}
	if !engines[lab.EngineKafka] || !engines[lab.EngineMemcached] || !engines[lab.EnginePostgres] {
		t.Fatalf("engines %v", engines)
	}
	kinds := map[string]bool{}
	for _, f := range env.Workload.Faults {
		if f.Target != "api" {
			t.Fatalf("fault %+v", f)
		}
		kinds[faultKind(f.Kind)] = true
	}
	if !kinds["delay"] || !kinds["stall"] {
		t.Fatalf("faults %+v", env.Workload.Faults)
	}
	if err := env.Manifest.Validate(); err != nil {
		t.Fatal(err)
	}
}
