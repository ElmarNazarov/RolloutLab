package compiler

import (
	"context"
	"slices"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

func exampleIR(t *testing.T, dir string) (*IR, []ModelGap) {
	t.Helper()
	reg, err := releases.LoadDir("../../examples/" + dir)
	if err != nil {
		t.Fatal(err)
	}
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
	ir, gaps, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	return ir, gaps
}

// RL-FR-07, RL-FR-10: the reference projects compile to a model without unknowns or coverage gaps:
// NestJS with one service like the FastAPI warehouse; Go (RabbitMQ and Kafka workers) and NestJS
// with a worker: the API, the worker and the orders.created channel.
func TestReferenceAppsIR(t *testing.T) {
	ns, gaps := exampleIR(t, "warehouse-nestjs")
	if len(gaps) != 0 || len(ns.Model.Unknowns) != 0 || len(ns.Model.Services) != 1 || len(ns.Model.Migrations) != 3 {
		t.Fatalf("nestjs model %+v gaps %+v", ns.Model, gaps)
	}
	gm, gaps := exampleIR(t, "warehouse-go")
	if len(gaps) != 0 || len(gm.Model.Unknowns) != 0 || len(gm.Model.Services) != 2 || len(gm.Model.Channels) != 1 || gm.Model.Channels[0].Name != "orders.created" {
		t.Fatalf("go model %+v gaps %+v", gm.Model, gaps)
	}
	km, gaps := exampleIR(t, "warehouse-go-kafka")
	if len(gaps) != 0 || len(km.Model.Unknowns) != 0 || len(km.Model.Services) != 2 || len(km.Model.Channels) != 1 || km.Model.Channels[0].Name != "orders.created" {
		t.Fatalf("go kafka model %+v gaps %+v", km.Model, gaps)
	}
	nw, gaps := exampleIR(t, "warehouse-nestjs-worker")
	if len(gaps) != 0 || len(nw.Model.Unknowns) != 0 || len(nw.Model.Services) != 2 || len(nw.Model.Channels) != 1 || nw.Model.Channels[0].Name != "orders.created" {
		t.Fatalf("nestjs worker model %+v gaps %+v", nw.Model, gaps)
	}
}

// RL-FR-08, RL-FR-09, RL-T-07: the planner finds the expand / roll / backfill / contract order for
// both reference projects (the Go worker rolls before the backfill, like the API) and refutes the
// pull request's migrate-first order.
func TestPlanReferenceApps(t *testing.T) {
	p := planner(t)
	for _, c := range []struct {
		dir  string
		want []string
	}{
		{"warehouse-nestjs", []string{"migrate:expand_orders", "deploy:api", "deploy:api", "migrate:populate_shipping_status", "migrate:remove_old_status"}},
		{"warehouse-go", []string{"migrate:expand_orders", "deploy:api", "deploy:api", "deploy:worker", "migrate:populate_shipping_status", "migrate:remove_old_status"}},
		{"warehouse-nestjs-worker", []string{"migrate:expand_orders", "deploy:api", "deploy:api", "deploy:worker", "migrate:populate_shipping_status", "migrate:remove_old_status"}},
		{"warehouse-go-kafka", []string{"migrate:expand_orders", "deploy:api", "deploy:api", "deploy:worker", "migrate:populate_shipping_status", "migrate:remove_old_status"}},
	} {
		ir, _ := exampleIR(t, c.dir)
		res, _, err := p.Plan(context.Background(), ir, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Verdict != "MODEL_CANDIDATES" || len(res.Candidates) == 0 {
			t.Fatalf("%s: verdict %s candidates %d", c.dir, res.Verdict, len(res.Candidates))
		}
		best := res.Candidates[0].Actions
		t.Logf("%s: best plan %v", c.dir, best)
		if !slices.Equal(best, c.want) {
			t.Fatalf("%s: best plan %v, want %v", c.dir, best, c.want)
		}
		if len(res.Supplied) != 1 || res.Supplied[0].Verdict != "MODEL_UNSAFE" || res.Supplied[0].Counterexample == nil {
			t.Fatalf("%s: supplied %+v", c.dir, res.Supplied)
		}
	}
}
