package benchlab

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The squawk arm reads the raw gcc-reporter output recorded for the OSS comparison.
func TestParseSquawk(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot, "benchmarks/results/oss-comparison/raw/squawk-miniflux-api-key-hash.txt"))
	if err != nil {
		t.Fatal(err)
	}
	a := ParseSquawk(string(b))
	if a.Status != StatusOK || !a.Flagged || !a.Breaking || !slices.Contains(a.Findings, "ban-drop-column") || !slices.Contains(a.Findings, "require-lock-timeout") {
		t.Fatalf("%+v", a)
	}
	h := ParseSquawk("/data/x.sql:1:0: warning: require-lock-timeout missing\n/data/x.sql:1:0: warning: require-statement-timeout missing\nexit 1\n")
	if h.Flagged || h.Breaking || len(h.Findings) != 2 {
		t.Fatalf("hygiene-only output flagged: %+v", h)
	}
	i := ParseSquawk("/data/x.sql:3:0: warning: require-concurrent-index-creation during normal index creation\n")
	if !i.Flagged || i.Breaking {
		t.Fatalf("%+v", i)
	}
	if e := ParseSquawk(""); e.Flagged || len(e.Findings) != 0 || e.Status != StatusOK {
		t.Fatalf("%+v", e)
	}
}
