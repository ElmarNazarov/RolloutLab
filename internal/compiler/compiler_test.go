package compiler

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

func warehouseIR(t *testing.T, release string) *IR {
	t.Helper()
	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases[release]
	inv, err := inventory.Build(reg, spec, inventory.Options{ApprovedContracts: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	b := policy.Builtin().Effective(policy.Budget{MaxPlans: spec.Budget.MaxPlans, MaxStates: spec.Budget.MaxStates})
	ir, _, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	return ir
}

// RL-FR-07: the compiled IR is deterministic for identical inputs.
func TestBuildDeterministic(t *testing.T) {
	a, b := warehouseIR(t, "release.yaml"), warehouseIR(t, "release.yaml")
	if a.Digest() != b.Digest() {
		t.Fatal("IR digest differs between identical builds")
	}
	if len(a.Model.Services) != 1 || a.Model.Services[0].NewVersion != NewLabel || len(a.Model.Migrations) != 3 {
		t.Fatalf("model: %+v", a.Model)
	}
	if _, err := json.Marshal(a); err != nil {
		t.Fatal(err)
	}
}

func planner(t *testing.T) *Planner {
	t.Helper()
	bin, err := FindPlanner()
	if err != nil {
		t.Skip("rolloutlab-planner binary not built (scripts/dev/build-planner.sh)")
	}
	if fi, err := os.Stat(bin); err == nil && fi.Mode()&0o111 == 0 {
		_ = os.Chmod(bin, 0o755)
	}
	return &Planner{Binary: bin, Timeout: 30 * time.Second}
}

// RL-FR-08/09, RL-T-07: the planner finds the expand/backfill/contract order and refutes the PR order.
func TestPlanWarehouse(t *testing.T) {
	p := planner(t)
	res, raw, err := p.Plan(context.Background(), warehouseIR(t, "release.yaml"), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || res.Verdict != "MODEL_CANDIDATES" || len(res.Candidates) == 0 {
		t.Fatalf("verdict %s candidates %d", res.Verdict, len(res.Candidates))
	}
	best := res.Candidates[0].Actions
	want := []string{"migrate:expand_orders", "deploy:api", "deploy:api", "migrate:populate_shipping_status", "migrate:remove_old_status"}
	if !slices.Equal(best, want) {
		t.Fatalf("best plan %v, want %v", best, want)
	}
	if len(res.Supplied) != 1 || res.Supplied[0].Verdict != "MODEL_UNSAFE" || res.Supplied[0].Counterexample == nil {
		t.Fatalf("supplied: %+v", res.Supplied)
	}
}

func TestPlannerRejectsInvalidIR(t *testing.T) {
	p := planner(t)
	ir := warehouseIR(t, "release.yaml")
	ir.Candidates = []Candidate{{ID: "bad", Actions: []string{"deploy:nope"}}}
	res, _, err := p.Plan(context.Background(), ir, false)
	if err == nil && res.Verdict != "MODEL_CANDIDATES" && res.Verdict != "NO_MODEL_PLAN" {
		t.Fatalf("unexpected: %+v", res)
	}
	if err == nil {
		for _, s := range res.Supplied {
			if s.ID == "bad" && s.Verdict == "MODEL_PASS" {
				t.Fatal("invalid candidate must not pass")
			}
		}
	}
}

func TestPlannerTimeout(t *testing.T) {
	p := planner(t)
	p.Timeout = time.Nanosecond
	if _, _, err := p.Plan(context.Background(), warehouseIR(t, "release.yaml"), false); err == nil {
		t.Fatal("expected deadline error")
	}
}
