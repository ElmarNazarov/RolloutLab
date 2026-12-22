package plugins

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// RL-FR-33, RL-NFR-19: plugin file reads are scoped to the plugin directory and bounded: a path
// that resolves outside the directory (a symlink swapped in after the walk) is refused, and a
// read never returns more than limit+1 bytes.
func TestPluginReadsAreRootScopedAndBounded(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big.yaml"), []byte(strings.Repeat("x", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "swapped.yaml")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if b, err := readBounded(root, "swapped.yaml", 1000); err == nil {
		t.Fatalf("read escaped the plugin directory: %q", b)
	}
	b, err := readBounded(root, "big.yaml", 10)
	if err != nil || len(b) != 11 {
		t.Fatalf("bounded read: %d bytes, %v", len(b), err)
	}
}
