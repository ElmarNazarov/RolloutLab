package rehearsal

import (
	"os"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-35: the VOLUME paths recorded with an image's pin reach the lab manifest of every container
// that runs exactly that pinned image, so the kube lab can make them writable; images without
// recorded volumes stay unrecorded, and a container whose digest differs from the pin gets none.
func TestEnvCarriesPinnedImageVolumes(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	pin := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	lock := releases.Lock{Images: map[string]string{"api-v1": pin("1"), "api-v2": pin("2"), "postgres-17": pin("3")},
		Volumes: map[string][]releases.PinnedVolume{"api-v1": {{Path: "/srv/data", ShipsContent: true}}, "api-v2": {}}}
	if err := releases.WriteLock(dir, lock); err != nil {
		t.Fatal(err)
	}
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	inv, err := inventory.Build(reg, spec, inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	imgs := map[string]string{}
	for _, im := range reg.Images {
		imgs[im.Image] = im.Digest
	}
	env, _, _, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: &lab.KubeRuntime{}, Images: imgs, LeaseSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range env.Manifest.Containers {
		seen[c.Name] = true
		switch c.Name {
		case "api-old":
			if !c.ImageVolumesPinned || len(c.ImageVolumes) != 1 || c.ImageVolumes[0] != (releases.PinnedVolume{Path: "/srv/data", ShipsContent: true}) {
				t.Fatalf("api-old %+v", c)
			}
		case "api-new":
			if !c.ImageVolumesPinned || len(c.ImageVolumes) != 0 {
				t.Fatalf("api-new %+v", c)
			}
		case "postgres":
			if c.ImageVolumesPinned || len(c.ImageVolumes) != 0 {
				t.Fatalf("postgres %+v", c)
			}
		}
	}
	if !seen["api-old"] || !seen["api-new"] || !seen["postgres"] {
		t.Fatalf("containers %v", seen)
	}
	if err := env.Manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	// Another digest than the pinned one: the recorded volumes do not describe it.
	imgs["rolloutlab-example/warehouse-api:v1"] = pin("9")
	env2, _, _, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: &lab.KubeRuntime{}, Images: imgs, LeaseSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range env2.Manifest.Containers {
		if c.Name == "api-old" && (c.ImageVolumesPinned || len(c.ImageVolumes) != 0) {
			t.Fatalf("volumes attached to another digest: %+v", c)
		}
	}
}
