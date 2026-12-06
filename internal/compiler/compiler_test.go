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

// synthetic builds a small spec + inventory without touching the example registry.
func synthetic() (releases.ReleaseSpec, *inventory.Inventory, policy.Budget) {
	spec := releases.ReleaseSpec{
		Seed: 7,
		Migrations: []releases.MigrationRef{
			{ID: "contract_drop_old", Phase: "contract"},
			{ID: "expand_new", Phase: "expand", DependsOn: &[]string{}},
		},
	}
	inv := &inventory.Inventory{
		Services: []inventory.Service{{Name: "api", Kind: "http", OldImage: "a:1", NewImage: "a:2", OldReplicas: 2, MaxSurge: 1}},
		Migrations: []inventory.MigrationEffect{
			{ID: "contract_drop_old", Phase: "contract", Kind: "sql", Removes: []string{"col:t.old"}, Transactional: true, Reversible: true},
			{ID: "expand_new", Phase: "expand", Kind: "sql", Adds: []string{"col:t.new"}, Transactional: true},
		},
		InitialSchema: []string{"col:t.old"},
	}
	b := policy.Budget{MaxPlans: 5, MaxStates: 1000, MaxTransitions: 50, SolverTimeoutMs: 1000}
	return spec, inv, b
}

func migration(t *testing.T, ir *IR, id string) Migration {
	t.Helper()
	for _, m := range ir.Model.Migrations {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("migration %s not in IR", id)
	return Migration{}
}

// RL-FR-07: an explicit `dependsOn: []` survives serialization as [] (the
// planner reads an absent field as "depends on the previous migration").
func TestExplicitEmptyDependsOnIsSerialized(t *testing.T) {
	spec, inv, b := synthetic()
	ir, _, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(ir.Model.Migrations)
	if err != nil {
		t.Fatal(err)
	}
	var ms []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ms); err != nil {
		t.Fatal(err)
	}
	if _, ok := ms[0]["dependsOn"]; ok {
		t.Fatalf("absent dependsOn must stay absent: %s", raw)
	}
	if got := string(ms[1]["dependsOn"]); got != "[]" {
		t.Fatalf("explicit empty dependsOn serialized as %q: %s", got, raw)
	}
}

// RL-FR-07, RL-FR-26: the inventory's reversibility reaches the IR. A backfill
// that overwrites pre-existing data with no rollback is an irreversible barrier; a removal stays
// one; an additive reversible-or-new-column change is not.
func TestMigrationIrreversibilityFromInventory(t *testing.T) {
	spec, inv, b := synthetic()
	spec.Migrations = append(spec.Migrations,
		releases.MigrationRef{ID: "overwrite_old", Phase: "backfill"},
		releases.MigrationRef{ID: "fill_new", Phase: "backfill"})
	inv.Migrations = append(inv.Migrations,
		inventory.MigrationEffect{ID: "overwrite_old", Phase: "backfill", Kind: "backfill", Adds: []string{"backfilled:t.old"}},
		inventory.MigrationEffect{ID: "fill_new", Phase: "backfill", Kind: "backfill", Adds: []string{"backfilled:t.new"}})
	ir, _, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"contract_drop_old": true, "expand_new": false, "overwrite_old": true, "fill_new": false}
	for id, irr := range want {
		m := migration(t, ir, id)
		if m.Irreversible == nil || *m.Irreversible != irr {
			t.Errorf("%s: irreversible=%v, want %v", id, m.Irreversible, irr)
		}
	}
}

// RL-FR-10: unknowns about services that are not in the model are not dropped:
// they stay in the IR (the planner treats them as always live) and are also reported as gaps.
// An unknown on the "new" side of an unchanged image is attributed to the binary that runs.
func TestUnknownsAboutUnmodeledServicesAreKept(t *testing.T) {
	spec, inv, b := synthetic()
	inv.Services = append(inv.Services, inventory.Service{Name: "same", Kind: "worker", OldImage: "s:1", NewImage: "s:1", OldReplicas: 1})
	inv.Unknowns = []inventory.Unknown{
		{Subject: "service:ghost", Reason: "service present in only one revision"},
		{Subject: "service:same@new", Reason: "dynamic SQL"},
	}
	ir, gaps, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	subjects := map[string]bool{}
	for _, u := range ir.Model.Unknowns {
		subjects[u.Subject] = true
	}
	if !subjects["service:ghost"] || !subjects["service:same@old"] {
		t.Fatalf("IR unknowns: %+v", ir.Model.Unknowns)
	}
	found := false
	for _, g := range gaps {
		found = found || g.Subject == "service:ghost"
	}
	if !found {
		t.Fatalf("unmodeled service must be a model gap: %+v", gaps)
	}
}

// RL-FR-07/09: planner round trip. The explicit empty dependency lets the
// expand run first (a plan exists), and an unmodeled service makes the verdict INCONCLUSIVE.
func TestPlannerRoundTripDependsOnAndUnknownService(t *testing.T) {
	p := planner(t)
	spec, inv, b := synthetic()
	inv.Usage = []inventory.VersionUsage{
		{Service: "api", Version: "old", Requires: []string{"col:t.old"}},
		{Service: "api", Version: "new", Requires: []string{"col:t.new"}},
	}
	ir, _, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := p.Plan(context.Background(), ir, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != "MODEL_CANDIDATES" || len(res.Candidates) == 0 || res.Candidates[0].Actions[0] != "migrate:expand_new" {
		t.Fatalf("verdict %s candidates %+v", res.Verdict, res.Candidates)
	}
	inv.Unknowns = []inventory.Unknown{{Subject: "service:ghost", Reason: "service present in only one revision"}}
	ir, _, err = Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	res, _, err = p.Plan(context.Background(), ir, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != "INCONCLUSIVE" {
		t.Fatalf("unmodeled service must be INCONCLUSIVE, got %s", res.Verdict)
	}
}
