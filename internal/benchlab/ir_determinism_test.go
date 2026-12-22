package benchlab

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// reportedCase is the case whose replay reported an IR digest mismatch in the 2026-12-22 lab run.
const reportedCase = "unsafe-db-contract-requires-dropped/memcached-py"

// writeShuffled writes the materialised tree of a case into dst in a seeded random file order, so
// that the directory entry order on disk differs between copies.
func writeShuffled(t *testing.T, src, dst string, seed int64) {
	t.Helper()
	var paths []string
	if err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			paths = append(paths, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	rand.New(rand.NewSource(seed)).Shuffle(len(paths), func(i, j int) { paths[i], paths[j] = paths[j], paths[i] })
	for _, p := range paths {
		rel, _ := filepath.Rel(src, p)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// caseIR loads a materialised case and builds its IR the way the campaign pipeline does: every
// release contract approved (the harness approves all generated inputs) and the policy budget.
func caseIR(t *testing.T, dir string) string {
	t.Helper()
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return regIR(t, reg)
}

func regIR(t *testing.T, reg *releases.Registry) string {
	t.Helper()
	spec := reg.Releases["release.yaml"]
	approved := map[string]bool{}
	for _, id := range spec.Contracts {
		approved[id] = true
	}
	inv, err := inventory.Build(reg, spec, inventory.Options{ApprovedContracts: approved})
	if err != nil {
		t.Fatal(err)
	}
	b := policy.Builtin().Effective(policy.Budget{MaxPlans: spec.Budget.MaxPlans, MaxStates: spec.Budget.MaxStates})
	ir, _, err := compiler.Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	return ir.Digest()
}

// RL-NFR-05, RL-FR-07 (no Docker, no planner): every RolloutBench lab case compiles to the same IR
// digest on every build: 200 builds of the reported case, 50 of every other case, each loaded once
// from a copy written in a shuffled file order and then rebuilt (Go randomises map iteration on
// every build, so an order that depends on a map shows up within a few builds).
func TestCaseIRDigestDeterministic(t *testing.T) {
	cs := mustGenerate(t)
	seen := false
	for ci, c := range cs {
		t.Run(c.ID, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "p")
			if _, err := Materialize(c, repoRoot, src); err != nil {
				t.Fatal(err)
			}
			want := caseIR(t, src)
			n, copies := 50, 3
			if c.ID == reportedCase {
				n, copies, seen = 200, 10, true
			}
			for k := 0; k < copies; k++ {
				dst := filepath.Join(t.TempDir(), "q")
				writeShuffled(t, src, dst, int64(ci*100+k))
				if got := caseIR(t, dst); got != want {
					t.Fatalf("shuffled copy %d: IR digest %s != %s", k, got, want)
				}
			}
			reg, err := releases.LoadDir(src)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < n; i++ {
				if got := regIR(t, reg); got != want {
					t.Fatalf("build %d: IR digest %s != %s", i, got, want)
				}
			}
		})
	}
	if !seen {
		t.Fatalf("case %s is not in the catalogue", reportedCase)
	}
}

// RL-NFR-05: the replay of the reported case from its signed bundle rebuilds the IR the campaign
// built (same digest, plan and verdict), repeatedly, through the real engine in model mode.
func TestReportedCaseReplayMatchesCampaign(t *testing.T) {
	if _, err := compiler.FindPlanner(); err != nil {
		t.Skip("planner binary not built (scripts/dev/build-planner.sh); set ROLLOUTLAB_PLANNER")
	}
	var cs Case
	for _, c := range mustGenerate(t) {
		if c.ID == reportedCase {
			cs = c
		}
	}
	if cs.ID == "" {
		t.Fatalf("case %s is not in the catalogue", reportedCase)
	}
	l, err := NewEngineLab(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	l.BundleDir = filepath.Join(t.TempDir(), "bundles")
	ctx := context.Background()
	for i := 0; i < 8; i++ {
		dir := filepath.Join(t.TempDir(), "p")
		if _, err := Materialize(cs, repoRoot, dir); err != nil {
			t.Fatal(err)
		}
		out, err := l.Campaign(ctx, cs, dir)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := l.Replay(ctx, cs, out)
		if err != nil {
			t.Fatal(err)
		}
		if !rep.Matches || rep.Verdict != out.Verdict {
			t.Fatalf("run %d: replay matches=%v verdict %s (campaign %s): %v", i, rep.Matches, rep.Verdict, out.Verdict, rep.Differences)
		}
	}
}
