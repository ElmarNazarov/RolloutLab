package campaign

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// RL-FR-27, RL-T-02: a source file above the former 4 MiB threshold but within the analysis cap is
// snapshotted into the CAS byte for byte; one above the cap is digested but has no snapshot entry.
func TestLargeSourceFileSnapshotted(t *testing.T) {
	if err := releases.SetSourceLimits(releases.SourceLimits{MaxFileBytes: 6 << 20, MaxTreeBytes: 64 << 20, MaxReleaseBytes: 64 << 20}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = releases.SetSourceLimits(releases.DefaultSourceLimits()) })

	dir := t.TempDir()
	src := "../../examples/warehouse"
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dir, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	large := bytes.Repeat([]byte("# large source line\n"), (5<<20)/20)
	if err := os.WriteFile(filepath.Join(dir, "app", "v2", "large.py"), large, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app", "v2", "over.py"), make([]byte, 6<<20+1), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := storage.NewMemStore("")
	if err != nil {
		t.Fatal(err)
	}
	cas, err := storage.NewFSCAS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rec, _ := storage.NewRecord(storage.KindProject, "demo-order", "demo-order", map[string]string{"name": "demo"})
	rec.Project = "demo-order"
	if err := st.Put(ctx, rec); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st, CAS: cas, Worker: "test-worker", Version: "test"}
	rel, err := e.ImportRelease(ctx, "demo-order", dir, "release.yaml", "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := rel.Snapshot["app/v2/large.py"]
	if !ok {
		t.Fatalf("a %d byte source file within the cap was not snapshotted", len(large))
	}
	rc, err := cas.Get(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil || !bytes.Equal(got, large) {
		t.Fatalf("snapshot differs from the source file (err %v, %d bytes)", err, len(got))
	}
	if _, ok := rel.Snapshot["app/v2/over.py"]; ok {
		t.Fatal("a file above the cap was snapshotted")
	}
}
