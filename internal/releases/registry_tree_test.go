package releases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// RL-T-02, RL-FR-02: a symlink inside a declared source tree is never silently skipped. ReadTree
// records it as an excluded, unanalysed entry whose digest binds the link target, so repointing
// it, or turning a file into a symlink, is drift in the source digest.
func TestSourceTreeSymlinkIsRecordedAndDigested(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, example, dir)
	link := filepath.Join(dir, "app", "v2", "linked.go")
	if err := os.Symlink("a.go", link); err != nil {
		t.Skip("symlinks unsupported")
	}
	digest := func(wantLink bool) string {
		t.Helper()
		reg, err := LoadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		files, err := reg.ReadTree("app/v2")
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range files {
			if strings.HasSuffix(f.Path, "linked.go") {
				found = true
				if wantLink && (f.Excluded == "" || !f.Oversized || f.Data != nil || f.Digest == "") {
					t.Fatalf("symlink entry not recorded as excluded and digested: %+v", f)
				}
			}
		}
		if !found {
			t.Fatal("symlink silently skipped by ReadTree")
		}
		res, _, err := Resolve(reg.Releases["release.yaml"], reg)
		if err != nil {
			t.Fatal(err)
		}
		return res.Inputs.Sources["api@new"]
	}
	a := digest(true)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("b.go", link); err != nil {
		t.Fatal(err)
	}
	b := digest(true)
	if a == b {
		t.Fatal("repointing a symlink is invisible to the source digest")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("b.go"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := digest(false); c == b {
		t.Fatal("a regular file and a symlink with the same text share a digest")
	}
}
