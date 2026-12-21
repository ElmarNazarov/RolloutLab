package releases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

func setLimits(t *testing.T, l SourceLimits) {
	t.Helper()
	if err := SetSourceLimits(l); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := SetSourceLimits(DefaultSourceLimits()); err != nil {
			t.Fatal(err)
		}
	})
}

func writeSized(t *testing.T, dir, name string, size int64) {
	t.Helper()
	b := make([]byte, size)
	copy(b, "# padding\n")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTreeOf(t *testing.T, dir string) (map[string]File, error) {
	t.Helper()
	copyTree(t, example, dir)
	reg, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files, err := reg.ReadTree("big")
	if err != nil {
		return nil, err
	}
	m := map[string]File{}
	for _, f := range files {
		m[filepath.Base(f.Path)] = f
	}
	return m, nil
}

// RL-FR-27, RL-T-02: the analysis hard cap and the tree cap are server-side limits with safe defaults
// and are validated: zero, negative, above the ceiling or a tree smaller than one file are refused.
func TestSourceLimitsValidation(t *testing.T) {
	d := DefaultSourceLimits()
	if d.MaxFileBytes != 64<<20 || d.MaxTreeBytes != 256<<20 {
		t.Fatalf("unexpected defaults: %+v", d)
	}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, l := range map[string]SourceLimits{
		"zero file":       {MaxFileBytes: 0, MaxTreeBytes: 1 << 20},
		"negative file":   {MaxFileBytes: -1, MaxTreeBytes: 1 << 20},
		"zero tree":       {MaxFileBytes: 1 << 10, MaxTreeBytes: 0},
		"file above cap":  {MaxFileBytes: MaxSourceFileCeiling + 1, MaxTreeBytes: MaxSourceTreeCeiling},
		"tree above cap":  {MaxFileBytes: 1 << 10, MaxTreeBytes: MaxSourceTreeCeiling + 1},
		"tree below file": {MaxFileBytes: 2 << 20, MaxTreeBytes: 1 << 20},
	} {
		if err := l.Validate(); err == nil || domain.CodeOf(err) != domain.CodeInvalidInput {
			t.Errorf("%s: want INVALID_INPUT, got %v", name, err)
		}
		if err := SetSourceLimits(l); err == nil {
			t.Errorf("%s: SetSourceLimits accepted invalid limits", name)
		}
	}
	if got := CurrentSourceLimits(); got != d {
		t.Fatalf("a refused limit changed the active limits: %+v", got)
	}
}

// RL-FR-27, RL-T-02: just below, at and just above the file cap: below and at are loaded for analysis,
// above is digested by streaming but never loaded or analysed. The previous 4 MiB threshold is gone.
func TestReadTreeCapBoundary(t *testing.T) {
	setLimits(t, SourceLimits{MaxFileBytes: 1000, MaxTreeBytes: 10000})
	dir := t.TempDir()
	for name, size := range map[string]int64{"below.py": 999, "at.py": 1000, "above.py": 1001} {
		writeSized(t, filepath.Join(dir, "big"), name, size)
	}
	files, err := readTreeOf(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"below.py", "at.py"} {
		f := files[name]
		if f.Oversized || int64(len(f.Data)) != f.Size || f.Digest == "" {
			t.Errorf("%s must be analysed: %+v", name, f)
		}
	}
	a := files["above.py"]
	if !a.Oversized || a.Data != nil || a.Size != 1001 || !strings.HasPrefix(a.Digest, "sha256:") {
		t.Fatalf("above.py must be digested but not loaded: %+v", a)
	}
}

// RL-FR-27: a file above the old 4 MiB threshold is analysed under the default cap; the default cap
// itself (64 MiB) and one byte above it behave as documented.
func TestReadTreeDefaultCap(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 128 MiB")
	}
	dir := t.TempDir()
	writeSized(t, filepath.Join(dir, "big"), "five.py", MaxFileBytes+1)
	writeSized(t, filepath.Join(dir, "big"), "at.py", 64<<20)
	files, err := readTreeOf(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if f := files["five.py"]; f.Oversized || len(f.Data) != MaxFileBytes+1 {
		t.Fatalf("a file above 4 MiB must be analysed under the default cap: %+v", f)
	}
	if f := files["at.py"]; f.Oversized || len(f.Data) != 64<<20 {
		t.Fatalf("a file at the default cap must be analysed: oversized=%v len=%d", f.Oversized, len(f.Data))
	}
	dir2 := t.TempDir()
	writeSized(t, filepath.Join(dir2, "big"), "over.py", 64<<20+1)
	files, err = readTreeOf(t, dir2)
	if err != nil {
		t.Fatal(err)
	}
	if f := files["over.py"]; !f.Oversized || f.Data != nil {
		t.Fatalf("a file above the default cap must not be loaded: %+v", f)
	}
}

// RL-FR-27, RL-T-02: the tree cap stays enforced and a change to a file above the cap is drift.
func TestReadTreeTreeLimitAndOversizedDrift(t *testing.T) {
	setLimits(t, SourceLimits{MaxFileBytes: 1000, MaxTreeBytes: 2500})
	dir := t.TempDir()
	writeSized(t, filepath.Join(dir, "big"), "a.py", 1000)
	writeSized(t, filepath.Join(dir, "big"), "b.py", 1000)
	if _, err := readTreeOf(t, dir); err != nil {
		t.Fatalf("a tree below the cap must load: %v", err)
	}
	writeSized(t, filepath.Join(dir, "big"), "c.py", 501)
	if _, err := readTreeOf(t, dir); err == nil || domain.CodeOf(err) != domain.CodeResourceLimit {
		t.Fatalf("a tree above the cap must be refused with RESOURCE_LIMIT, got %v", err)
	}
	dir2 := t.TempDir()
	writeSized(t, filepath.Join(dir2, "big"), "huge.py", 2000)
	before, err := readTreeOf(t, dir2)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir2, "big", "huge.py"))
	b[1999] = 1
	if err := os.WriteFile(filepath.Join(dir2, "big", "huge.py"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := readTreeOf(t, dir2)
	if err != nil {
		t.Fatal(err)
	}
	if before["huge.py"].Digest == after["huge.py"].Digest {
		t.Fatal("a change to a file above the cap is invisible to its digest")
	}
}
