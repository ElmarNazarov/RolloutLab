package releases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pinnedWarehouse(t *testing.T, lock string) (*Registry, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, LockFileNm), []byte(lock), 0o644); err != nil {
		t.Fatal(err)
	}
	return LoadDir(dir)
}

var (
	pinA = "sha256:" + strings.Repeat("a", 64)
	pinB = "sha256:" + strings.Repeat("b", 64)
)

// RL-FR-35: the pin file records the VOLUME paths of each pinned image (read from the image
// configuration at pin time, since the Kubernetes API cannot read it) and whether the image ships
// content there; an image with an empty list was inspected and declares none; an image without an
// entry has unrecorded volumes. Only clean absolute paths of pinned images are accepted.
func TestLockRecordsImageVolumes(t *testing.T) {
	reg, err := pinnedWarehouse(t, `{"images": {"api-v1": "`+pinA+`", "api-v2": "`+pinB+`"},
		"volumes": {"api-v1": [{"path": "/srv/data", "shipsContent": true}, {"path": "/var/cache/app"}], "api-v2": []}}`)
	if err != nil {
		t.Fatal(err)
	}
	v1, v2, pg := reg.Images["api-v1"], reg.Images["api-v2"], reg.Images["postgres-17"]
	if !v1.VolumesPinned || len(v1.Volumes) != 2 || v1.Volumes[0] != (PinnedVolume{Path: "/srv/data", ShipsContent: true}) || v1.Volumes[1].Path != "/var/cache/app" {
		t.Fatalf("api-v1 %+v", v1)
	}
	if !v2.VolumesPinned || len(v2.Volumes) != 0 {
		t.Fatalf("api-v2 %+v", v2)
	}
	if pg.VolumesPinned {
		t.Fatalf("postgres-17 has no recorded volumes: %+v", pg)
	}
	for name, vols := range map[string]string{
		"relative":       `{"api-v1": [{"path": "srv"}]}`,
		"root":           `{"api-v1": [{"path": "/"}]}`,
		"dot-dot":        `{"api-v1": [{"path": "/srv/../etc"}]}`,
		"trailing slash": `{"api-v1": [{"path": "/srv/"}]}`,
		"proc":           `{"api-v1": [{"path": "/proc/self"}]}`,
		"sys":            `{"api-v1": [{"path": "/sys"}]}`,
		"dev":            `{"api-v1": [{"path": "/dev/shm"}]}`,
		"newline":        `{"api-v1": [{"path": "/srv\nx"}]}`,
		"duplicate":      `{"api-v1": [{"path": "/srv"}, {"path": "/srv"}]}`,
		"unknown ref":    `{"nope": [{"path": "/srv"}]}`,
		"unpinned ref":   `{"postgres-17": [{"path": "/var/lib/postgresql/data"}]}`,
		"unknown field":  `{"api-v1": [{"path": "/srv", "exec": true}]}`,
	} {
		if _, err := pinnedWarehouse(t, `{"images": {"api-v1": "`+pinA+`"}, "volumes": `+vols+`}`); err == nil {
			t.Errorf("%s: accepted %s", name, vols)
		}
	}
	many := make([]string, 65)
	for i := range many {
		many[i] = `{"path": "/v` + strings.Repeat("x", i+1) + `"}`
	}
	if _, err := pinnedWarehouse(t, `{"images": {"api-v1": "`+pinA+`"}, "volumes": {"api-v1": [`+strings.Join(many, ",")+`]}}`); err == nil {
		t.Error("more than 64 volumes accepted")
	}
	// WriteLock keeps an inspected image without volumes as an empty list (recorded: none).
	dir := t.TempDir()
	if err := WriteLock(dir, Lock{Images: map[string]string{"api-v1": pinA}, Volumes: map[string][]PinnedVolume{"api-v1": {}}}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, LockFileNm))
	if !strings.Contains(string(b), `"api-v1": []`) {
		t.Fatalf("lock %s", b)
	}
}
