package rehearsal

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

var best = []string{"migrate:expand_orders", "deploy:api", "deploy:api", "migrate:populate_shipping_status", "migrate:remove_old_status"}

// warehouseEnv needs a docker socket and the example images (just example-images).
func warehouseEnv(t *testing.T, release string) *Env {
	t.Helper()
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run lab rehearsals")
	}
	rt, err := lab.NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases[release]
	inv, err := inventory.Build(reg, spec, inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		ii, err := rt.C.ImageInspect(context.Background(), im.Image)
		if err != nil {
			t.Skip("example image missing (just example-images): ", err)
		}
		imgs[im.Image] = ii.ID
	}
	env, excluded, _, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: rt, Images: imgs, LeaseSeconds: 900})
	if err != nil {
		t.Fatal(err)
	}
	if len(excluded) != 0 {
		t.Fatalf("excluded: %v", excluded)
	}
	env.Workload.Schedule.PerStep = 6
	env.Workload.Schedule.MaxRPS = 0
	return env
}

func labID(p string) string { return p + time.Now().Format("150405") }

// RL-T-11, RL-T-12 (S1): the model-best plan passes in the lab; the PR order is observed unsafe.
func TestWarehouseRehearsal(t *testing.T) {
	env := warehouseEnv(t, "release.yaml")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	tr := env.Run(ctx, best, RunOptions{LabID: labID("t-best-")})
	if st := tr.Status(); st != oracle.Pass {
		for _, c := range tr.Checkpoints {
			t.Logf("cp %d %s: %+v", c.AfterSteps, c.Phase, c.Results)
		}
		t.Fatalf("best plan: %s infra=%s failure=%s", st, tr.InfraError, tr.Failure)
	}
	pr := env.Run(ctx, env.Spec.Candidates[0].Actions, RunOptions{LabID: labID("t-pr-"), StopOnFail: true})
	if st := pr.Status(); st != oracle.Fail {
		t.Fatalf("pr-author order: %s infra=%s", st, pr.InfraError)
	}
	cp, r, _ := pr.FirstFailure()
	t.Logf("pr-author first failure after %d steps: %s %s", cp.AfterSteps, r.Invariant, r.Detail)

	rec := env.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 2, ModelRollbackSafe: true, Main: tr, LabPrefix: labID("t-rec-"), AllowForward: true})
	if rec.Verdict != domain.RecoveryRollbackTested {
		t.Fatalf("recovery@2: %+v", rec)
	}
	one := 3
	rec = env.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 5, ModelRollbackSafe: false, ModelDetail: "contract dropped", FirstIrreversible: &one, Main: tr, LabPrefix: labID("t-rec5-"), AllowForward: false})
	if rec.Verdict != domain.RecoveryRestoreTestedWithLoss {
		for _, x := range rec.Trials {
			t.Logf("trial %s %s %s", x.Method, x.Status, x.Detail)
		}
		t.Fatalf("recovery@5: %s", rec.Verdict)
	}
	t.Logf("declared loss at 5: %d writes", len(rec.DeclaredLoss))
}

// RL-T-05, RL-NFR-06 (S1-neg): without the NULL fallback the legacy edge class leaves shipping_status incomplete.
func TestWarehouseNegativeNulls(t *testing.T) {
	env := warehouseEnv(t, "release-negative-nulls.yaml")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	tr := env.Run(ctx, best, RunOptions{LabID: labID("t-neg-")})
	cp, r, ok := tr.FirstFailure()
	if !ok || r.Invariant != "shipping-status-complete-v1" {
		t.Fatalf("expected shipping-status-complete failure, got %v %+v (infra=%s)", ok, r, tr.InfraError)
	}
	t.Logf("failure at %d (%s): %s", cp.AfterSteps, cp.Phase, r.Detail)
}

// RL-FR-33: a migration recipe served by an activated plugin adapter runs in the lab exactly like
// an approved SQL recipe, and its --rollback lines become a tested reverse migration.
func TestPluginAdaptedMigrationRuns(t *testing.T) {
	env := warehouseEnv(t, "release.yaml")
	rc := env.Registry.Recipes["migration-01"]
	rc.Kind, rc.File = "liquibase", "db/changelog/001-expand.sql"
	env.Registry.Recipes["migration-01"] = rc
	env.Registry.Adapted["migration-01"] = releases.AdapterOutput{
		SQL:      "ALTER TABLE public.orders ADD COLUMN shipping_status text;\nALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';\n",
		Rollback: "ALTER TABLE orders DROP COLUMN shipping_status;\n",
		Plugin:   "liquibase-formatted-sql@1.0.0",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	tr := env.Run(ctx, best, RunOptions{LabID: labID("t-plg-")})
	if st := tr.Status(); st != oracle.Pass {
		t.Fatalf("plugin-adapted plan: %s infra=%s failure=%s", st, tr.InfraError, tr.Failure)
	}
}
