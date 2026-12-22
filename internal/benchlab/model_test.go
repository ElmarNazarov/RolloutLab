package benchlab

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
)

// devCatalogue returns the development cases only: this test is part of designing the families,
// so it goes through the tuning guard and never sees a holdout case.
func devCatalogue(t *testing.T) []Case {
	t.Helper()
	cs := mustGenerate(t)
	hm := map[string]bool{}
	for _, id := range SelectHoldout(cs, HoldoutSeed) {
		hm[id] = true
	}
	dev, err := Tuning(cs, hm, nil)
	if err != nil {
		t.Fatal(err)
	}
	return dev
}

// RL-NFR-06, RL-T-08, RL-T-23 (model level, development cases only): with the real planner, no
// unsafe or alternative case's PR-author order is MODEL_PASS and no unsafe case gets a passing
// planner order; every alternative case has a passing planner order that is not the PR order, and
// every control's PR-author order is MODEL_PASS. The lab run (scripts/bench/lab.sh) is what confirms
// or refutes these at lab level.
func TestDevCasesModelLevel(t *testing.T) {
	if _, err := compiler.FindPlanner(); err != nil {
		t.Skip("planner binary not built (scripts/dev/build-planner.sh); set ROLLOUTLAB_PLANNER")
	}
	l, err := NewEngineLab(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	l.BundleDir = ""
	ctx := context.Background()
	for _, c := range devCatalogue(t) {
		t.Run(c.ID, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "p")
			if _, err := Materialize(c, repoRoot, dir); err != nil {
				t.Fatal(err)
			}
			out, err := l.Campaign(ctx, c, dir)
			if err != nil {
				t.Fatal(err)
			}
			var passing [][]string
			for _, cand := range out.Candidates {
				if cand.Origin == "model" && cand.Model == "MODEL_PASS" {
					passing = append(passing, cand.Actions)
				}
			}
			pr := out.PRAuthor
			if pr == nil {
				t.Fatalf("no pr-author candidate: %+v", out)
			}
			t.Logf("verdict=%s pr=%s passing=%d first=%v states=%d", out.Verdict, pr.Model, len(passing), first(passing), out.StatesExplored)
			if out.Verdict == "TESTED_PASS" || out.GatePassed {
				t.Fatalf("model-only campaign passed: %s", out.Verdict)
			}
			switch c.Expected.Label {
			case LabelUnsafe:
				if pr.Model == "MODEL_PASS" || len(passing) > 0 {
					t.Fatalf("unsafe case: pr %s, passing planner orders %v", pr.Model, passing)
				}
			case LabelAlternative:
				if pr.Model == "MODEL_PASS" {
					t.Fatalf("alternative case: PR order MODEL_PASS")
				}
				if !slices.ContainsFunc(passing, func(a []string) bool { return !slices.Equal(a, c.Variant.PR) }) {
					t.Fatalf("alternative case: no passing planner order (pr %s)", pr.Model)
				}
			case LabelControl:
				if pr.Model != "MODEL_PASS" {
					t.Fatalf("control: PR order %s", pr.Model)
				}
			}
			if c.Expected.PRAuthor == "unsafe" && pr.Model != "MODEL_UNSAFE" {
				t.Logf("note: PR order is %s, not MODEL_UNSAFE (not detected at model level)", pr.Model)
			}
		})
	}
}

func first(xs [][]string) []string {
	if len(xs) == 0 {
		return nil
	}
	return xs[0]
}
