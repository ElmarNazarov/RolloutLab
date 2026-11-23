package releases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/schemas"
)

const example = "../../examples/warehouse"

func TestLoadWarehouseExample(t *testing.T) {
	reg, err := LoadDir(example)
	if err != nil {
		t.Fatal(err)
	}
	if reg.Project.ID != "demo-order" || len(reg.Contracts) != 2 || len(reg.Invariants) != 5 || len(reg.Releases) != 2 {
		t.Fatalf("unexpected registry: %d contracts %d invariants %d releases", len(reg.Contracts), len(reg.Invariants), len(reg.Releases))
	}
	spec := reg.Releases["release.yaml"]
	res, missing, err := Resolve(spec, reg)
	if err != nil {
		t.Fatal(err)
	}
	// App images are not pinned in the committed example: resolution must ask, not guess (S7).
	need := map[string]bool{}
	for _, m := range missing {
		need[m.Ref] = true
	}
	if !need["api-v1"] || !need["api-v2"] {
		t.Fatalf("unpinned images must be reported missing: %+v", missing)
	}
	if res.Digest == "" || len(res.Approvables) < 5 {
		t.Fatalf("resolved: %+v", res)
	}
}

// RL-T-02: any input digest mutation after creation is detected as drift.
func TestDriftDetected(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, example, dir)
	reg, _ := LoadDir(dir)
	a, _, err := Resolve(reg.Releases["release.yaml"], reg)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "migrations", "003_contract.sql")
	if err := os.WriteFile(p, []byte("ALTER TABLE orders DROP COLUMN sku;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg2, _ := LoadDir(dir)
	b, _, _ := Resolve(reg2.Releases["release.yaml"], reg2)
	d := Drift(a, b)
	if len(d) == 0 || !strings.Contains(strings.Join(d, ";"), "recipe migration-03") {
		t.Fatalf("drift not detected: %v", d)
	}
	if a.Digest == b.Digest {
		t.Fatal("binding digest unchanged")
	}
}

func TestRejectsHostileInput(t *testing.T) {
	for _, rel := range []string{"../etc/passwd", "/etc/passwd", "a/../../b", "C:/x", "a\\b"} {
		if _, err := SafeRel(rel); err == nil {
			t.Fatalf("%s accepted", rel)
		}
	}
	var spec ReleaseSpec
	bad := []string{
		"apiVersion: rolloutlab.io/v1\nproject: x\n",                  // missing fields
		"apiVersion: rolloutlab.io/v1\nproject: x\nunknownField: 1\n", // unknown field
		"a: &a [*a, *a]\n",       // alias recursion
		"---\na: 1\n---\nb: 2\n", // multi doc
	}
	for _, b := range bad {
		if err := Decode([]byte(b), schemas.ReleaseSpec, &spec); err == nil {
			t.Fatalf("accepted: %q", b)
		}
	}
	big := make([]byte, MaxDocBytes+1)
	if err := Decode(big, schemas.ReleaseSpec, &spec); err == nil {
		t.Fatal("oversized document accepted")
	}
}

func TestSymlinkRejected(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, example, dir)
	target := filepath.Join(dir, "db", "baseline.sql")
	_ = os.Remove(target)
	if err := os.Symlink("/etc/hostname", target); err != nil {
		t.Skip("symlinks unsupported")
	}
	if _, err := LoadDir(dir); err == nil {
		t.Fatal("symlink accepted")
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}
