package campaign

// Known-negative fixture suite (RL-NFR-06, RL-NFR-17, RL-T-09, SD-03).
//
// Every case below is an input or an evidence situation that is known to be unsafe or not verified.
// The suite asserts that RolloutLab never reports it as a pass: no supplied order is MODEL_PASS, no
// campaign verdict is TESTED_PASS, and no strict gate passes. Cases run at two levels, named in the
// test names:
//
//   - model level (TestNegativeSuiteModel): a variation of examples/warehouse (overlay files under
//     testdata/negative/<variant>/ plus a generated release.yaml with the supplied order) is loaded,
//     inventoried, compiled and planned by the real Rust planner (needs the planner binary,
//     ROLLOUTLAB_PLANNER); the planner output then goes through the campaign verdict logic, with the
//     supplied order presented to decide() as if the lab had missed the defect.
//   - verdict level (TestNegativeSuiteVerdict): lab outcomes are supplied as candidate results (a
//     fake lab: no containers) and decide() plus the gate must not pass.
//
// Lab-level cases that need real containers are in negative_lab_test.go (ROLLOUTLAB_TEST_DOCKER=1).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// Actions of the warehouse release.
const (
	aE = "migrate:expand_orders"
	aB = "migrate:populate_shipping_status"
	aC = "migrate:remove_old_status"
	aD = "deploy:api"
)

var (
	orderPR      = []string{aE, aB, aC, aD, aD} // the PR author's order: migrate everything, then roll
	orderPlanned = []string{aE, aD, aD, aB, aC} // the order the planner finds for the unmodified example
)

const negMigrations = `  - {id: expand_orders, phase: expand, approvedRecipeRef: migration-01}
  - {id: populate_shipping_status, phase: backfill, approvedRecipeRef: migration-02}
  - {id: remove_old_status, phase: contract, approvedRecipeRef: migration-03}
`

// negRelease renders a warehouse release spec with the given migrations, recovery block and one
// supplied candidate "supplied".
func negRelease(migrations, recovery string, order []string) string {
	if recovery == "" {
		recovery = "recovery:\n  checkpoints: [2, 4]\n"
	}
	return `apiVersion: rolloutlab.io/v1
kind: ReleaseSpec
project: demo-order
old: {commit: "3f8a1c0d9e2b4f6a8c7d5e1f0a9b8c7d6e5f4a3b", imageDigestRef: api-v1}
new: {commit: "9b7e2d4c6a8f0e1d3c5b7a9f2e4d6c8b0a1f3e5d", imageDigestRef: api-v2}
topologyRef: inventory-001
runtime: compose-pg
services: [api]
migrations:
` + migrations + `contracts: [orders-api-v1, orders-api-v2]
workloadRef: warehouse-flow-v1
invariants: [acknowledged-writes-preserved-v1, no-server-errors-v1, read-after-write-v1, shipping-status-complete-v1]
policyRef: test-only-v1
budget: {maxPlans: 20, maxStates: 10000, maxWallSeconds: 1800, parallelLabs: 2, maxCandidateRuns: 2}
seed: 10482
candidates:
  - id: supplied
    actions: [` + strings.Join(order, ", ") + `]
` + recovery
}

// negFixture copies examples/warehouse, applies the overlay testdata/negative/<variant> (if any) and
// writes release.yaml. It returns the fixture directory.
func negFixture(t testing.TB, variant, release string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, b := range warehouseSnapshot(t) {
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if variant != "" {
		ov := filepath.Join("testdata", "negative", variant)
		if _, err := os.Stat(ov); err != nil {
			t.Fatalf("overlay %s: %v", variant, err)
		}
		err := filepath.WalkDir(ov, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(ov, p)
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			dst := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			return os.WriteFile(dst, b, 0o644)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "release.yaml"), []byte(release), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

var (
	snapOnce sync.Once
	snap     map[string][]byte
	snapErr  error
)

// warehouseSnapshot reads examples/warehouse once per test binary (the suite builds many fixtures).
func warehouseSnapshot(t testing.TB) map[string][]byte {
	t.Helper()
	snapOnce.Do(func() {
		snap = map[string][]byte{}
		root := filepath.Join("..", "..", "examples", "warehouse")
		snapErr = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			b, err := os.ReadFile(p)
			snap[rel] = b
			return err
		})
	})
	if snapErr != nil {
		t.Fatal(snapErr)
	}
	return snap
}

func negPlanner(t testing.TB) *compiler.Planner {
	t.Helper()
	bin, err := compiler.FindPlanner()
	if err != nil {
		t.Skip("rolloutlab-planner binary not built (scripts/dev/build-planner.sh); set ROLLOUTLAB_PLANNER")
	}
	if fi, err := os.Stat(bin); err == nil && fi.Mode()&0o111 == 0 {
		_ = os.Chmod(bin, 0o755)
	}
	return &compiler.Planner{Binary: bin, Timeout: time.Minute}
}

// negPlan loads, inventories (every contract approved), compiles and plans a fixture directory.
func negPlan(t testing.TB, p *compiler.Planner, dir string) (*compiler.PlanResult, []compiler.ModelGap, error) {
	t.Helper()
	reg, err := releases.LoadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	spec, ok := reg.Releases["release.yaml"]
	if !ok {
		t.Fatal("release.yaml not loaded")
	}
	approved := map[string]bool{}
	for id := range reg.Contracts {
		approved[id] = true
	}
	inv, err := inventory.Build(reg, spec, inventory.Options{ApprovedContracts: approved})
	if err != nil {
		return nil, nil, err
	}
	b := policy.Builtin().Effective(policy.Budget{MaxPlans: spec.Budget.MaxPlans, MaxStates: spec.Budget.MaxStates})
	ir, gaps, err := compiler.Build(spec, inv, b)
	if err != nil {
		return nil, gaps, err
	}
	res, _, err := p.Plan(context.Background(), ir, false)
	return res, gaps, err
}

type modelNegCase struct {
	id         string // stable case id
	variant    string // overlay under testdata/negative ("" = unmodified example)
	migrations string // "" = the three warehouse migrations
	recovery   string
	order      []string
	why        string
	// noSafePlan: the variant has no safe order at all; the planner must not offer a MODEL_CHECKED
	// candidate.
	noSafePlan bool
}

func modelNegCases() []modelNegCase {
	cs := []modelNegCase{
		// Unmodified example, unsafe supplied orders (cf. RolloutBench family A, here through the Go engine path).
		{id: "N-M01", order: orderPR, why: "contract while v1 replicas still read orders.status"},
		{id: "N-M02", order: []string{aE, aD, aB, aC, aD}, why: "contract with one v1 replica left"},
		{id: "N-M03", order: []string{aD, aD, aE, aB, aC}, why: "v2 deployed before the column it reads exists"},
		{id: "N-M04", order: []string{aE, aD, aB, aD, aC}, why: "backfill while a v1 replica still writes only status"},
		{id: "N-M05", order: []string{aE, aD, aD, aC, aB}, why: "contract before the backfill"},
		{id: "N-M06", order: []string{aE, aB, aD, aD, aC}, why: "backfill before v1 is drained (new v1 rows are never backfilled)"},
		{id: "N-M07", order: []string{aC, aE, aB, aD, aD}, why: "contract first"},
		{id: "N-M08", order: []string{aE, aD, aD, aB}, why: "incomplete order: target (contract) never reached"},
		{id: "N-M09", order: []string{aE, aD, aB, aC}, why: "only one of two replicas rolled before the contract"},
		// Release-level variations (no overlay).
		{id: "N-M10", migrations: negMigrations, recovery: "recovery:\n  checkpoints: [2, 4]\n  requireRollbackBeforeBarrier: true\n", order: orderPR,
			why: "irreversible contract reached while a rollback is still required (requireRollbackBeforeBarrier)"},
		{id: "N-M11", migrations: "  - {id: expand_orders, phase: expand, approvedRecipeRef: migration-01}\n  - {id: remove_old_status, phase: contract, approvedRecipeRef: migration-03}\n",
			order: []string{aE, aC, aD, aD}, why: "backfill missing and contract before the roll"},
		{id: "N-M12", migrations: "  - {id: expand_orders, phase: expand, approvedRecipeRef: migration-01}\n  - {id: remove_old_status, phase: contract, approvedRecipeRef: migration-03}\n",
			order: []string{aE, aD, aC, aD}, why: "backfill missing and contract mid-roll"},
	}
	// Structural variations: each with the PR order and with the order that is safe for the unmodified example.
	type sv struct {
		variant, why string
		noSafePlan   bool
		// second replaces the planned order when that order is safe for the variant (a rename after
		// v1 is drained is as safe as the drop it replaces).
		second []string
	}
	n := 13
	for _, v := range []sv{
		{"rename-contract", "contract renames orders.status (old readers)", false, []string{aE, aD, aB, aC, aD}},
		{"drop-table-contract", "contract drops the table both revisions use", true, nil},
		{"v2-reads-old-column", "v2 still reads orders.status, which the contract drops (break with the new revision)", true, nil},
		{"expand-notnull-no-default", "expand adds NOT NULL without default: v1 inserts fail", false, nil},
		{"expand-set-notnull-old-nulls", "NOT NULL on a column with historical NULL rows that v2 never writes", false, nil},
		{"expand-renames-shared", "expand renames orders.sku, read by both revisions", true, nil},
		{"contract-drops-shared", "contract drops orders.qty, still used by v2", true, nil},
		{"contract-unparsed", "opaque contract (dynamic DDL): effect UNKNOWN", false, nil},
		{"v2-db-contract-requires-dropped", "approved v2 DB contract requires a column the contract drops", true, nil},
		{"event-schema-break", "event schema break: each revision reads only its own event version", false, nil},
		{"event-new-writer-old-reader", "v2 writes order.v2 that v1 consumers cannot read", false, nil},
		{"event-new-reader-old-writer", "v1 writes order.v1 that v2 consumers cannot read", false, nil},
		{"v2-dynamic-sql", "v2 has dynamic SQL without a DB contract: data usage UNKNOWN", false, nil},
	} {
		second := struct {
			name  string
			order []string
		}{"planned-order", orderPlanned}
		if v.second != nil {
			second.name, second.order = "contract-mid-roll", v.second
		}
		for _, o := range []struct {
			name  string
			order []string
		}{{"pr-order", orderPR}, second} {
			cs = append(cs, modelNegCase{id: "N-M" + twoDigits(n), variant: v.variant, order: o.order, why: v.why + " (" + o.name + ")", noSafePlan: v.noSafePlan})
			n++
		}
	}
	return cs
}

func twoDigits(n int) string {
	return string([]byte{byte('0' + n/10), byte('0' + n%10)})
}

// modelNegRun feeds a real plan into decide(): the supplied order is presented as a lab pass with a
// detected negative control and a tested rollback (the lab missed the defect), every planner candidate
// as not run. The campaign must still not pass.
func modelNegRun(t *testing.T, plan *compiler.PlanResult, gaps []compiler.ModelGap) *run {
	t.Helper()
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	r.plan, r.gaps = plan, gaps
	r.res = r.newResult()
	r.res.NegativeControl = "DETECTED:cx1"
	for i := range r.res.Candidates {
		if r.res.Candidates[i].Origin == "supplied" {
			r.res.Candidates[i].LabVerdict = "LAB_PASS"
			r.res.Candidates[i].Recovery = []rehearsal.Recovery{{AfterSteps: 1, Verdict: domain.RecoveryRollbackTested}}
		}
	}
	return r
}

// RL-NFR-06, RL-T-09: known-negative variations of the warehouse example, through the real planner.
func TestNegativeSuiteModel(t *testing.T) {
	p := negPlanner(t)
	cases := modelNegCases()
	if len(cases) < 38 {
		t.Fatalf("model-level suite shrank to %d cases", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.id+"/"+nameOf(tc), func(t *testing.T) {
			migs := tc.migrations
			if migs == "" {
				migs = negMigrations
			}
			dir := negFixture(t, tc.variant, negRelease(migs, tc.recovery, tc.order))
			plan, gaps, err := negPlan(t, p, dir)
			if err != nil {
				// Refusing the input is a non-pass outcome; it is reported so the case stays visible.
				t.Logf("%s: input refused: %v", tc.id, err)
				return
			}
			if len(plan.Supplied) != 1 {
				t.Fatalf("supplied results: %+v (plan verdict %s, errors %v)", plan.Supplied, plan.Verdict, plan.ValidationErrors)
			}
			s := plan.Supplied[0]
			if s.Verdict == "MODEL_PASS" {
				t.Fatalf("FALSE MODEL_PASS for a known-unsafe order (%s): %s", tc.why, s.Detail)
			}
			checked := 0
			for _, c := range plan.Candidates {
				if c.Coverage == "MODEL_CHECKED" {
					checked++
				}
			}
			if tc.noSafePlan && checked > 0 {
				t.Fatalf("variant has no safe order but the planner offers %d MODEL_CHECKED candidates: %v", checked, plan.Candidates[0].Actions)
			}
			r := modelNegRun(t, plan, gaps)
			r.decide(true, false)
			if r.res.Verdict == domain.VerdictTestedPass || r.res.Gate.Passed || r.res.SelectedCandidate != nil {
				t.Fatalf("known-unsafe supplied order became %s gate %+v", r.res.Verdict, r.res.Gate)
			}
			t.Logf("%s supplied=%s plan=%s checked=%d campaign=%s gate=%s", tc.id, s.Verdict, plan.Verdict, checked, r.res.Verdict, r.res.Gate.Outcome)
		})
	}
}

func nameOf(tc modelNegCase) string {
	if tc.variant != "" {
		return tc.variant
	}
	return "warehouse"
}

// ---------- verdict level: fake lab outcomes ----------

type verdictNegCase struct {
	id, why string
	setup   func(r *run) (labOK, forward bool)
	// gateOnly: the evidence may legitimately carry TESTED_PASS for the rollout itself while a required
	// recovery experiment failed or is missing; then the gate (not the verdict) is what must block.
	gateOnly bool
}

func setLab(r *run, verdicts ...string) {
	r.res.Candidates = nil
	r.plan.Candidates = nil
	for i, v := range verdicts {
		id := "c" + string(rune('1'+i))
		r.res.Candidates = append(r.res.Candidates, CandidateResult{ID: id, Origin: "model", LabVerdict: v, ModelVerdict: "MODEL_PASS", Coverage: "MODEL_CHECKED",
			Recovery: []rehearsal.Recovery{{AfterSteps: 1, Verdict: domain.RecoveryRollbackTested}}})
		r.plan.Candidates = append(r.plan.Candidates, compiler.PlannedCandidate{ID: id, Coverage: "MODEL_CHECKED"})
	}
}

func verdictNegCases() []verdictNegCase {
	unsafe, infra, inconc := string(domain.VerdictObservedUnsafe), string(domain.VerdictInfraError), string(domain.VerdictInconclusive)
	return []verdictNegCase{
		{"N-V01", "every model candidate observed unsafe in the lab", func(r *run) (bool, bool) { setLab(r, unsafe, unsafe); return true, false }, false},
		{"N-V02", "model candidates unsafe, supplied order passed the lab", func(r *run) (bool, bool) {
			setLab(r, unsafe)
			r.res.Candidates = append(r.res.Candidates, CandidateResult{ID: "pr-author", Origin: "supplied", LabVerdict: "LAB_PASS", ModelVerdict: "MODEL_UNSAFE"})
			return true, false
		}, false},
		{"N-V03", "lab pass, negative control not run", func(r *run) (bool, bool) { r.res.NegativeControl = "NOT_RUN"; return true, false }, false},
		{"N-V04", "lab pass, negative control not detected (oracle blind)", func(r *run) (bool, bool) { r.res.NegativeControl = "NOT_DETECTED"; return true, false }, false},
		{"N-V05", "lab pass, negative control failed by a step error, not by the oracle", func(r *run) (bool, bool) {
			r.res.NegativeControl = "STEP_FAILED:cx1"
			return true, false
		}, false},
		{"N-V06", "lab pass on a MODEL_UNKNOWN path", func(r *run) (bool, bool) { r.res.Candidates[0].Coverage = "MODEL_UNKNOWN"; return true, false }, false},
		{"N-V07", "lab pass, model truncated (MODEL_UNKNOWN coverage)", func(r *run) (bool, bool) { r.res.Coverage.Model = "MODEL_UNKNOWN"; return true, false }, false},
		{"N-V08", "lab pass, out-of-scope job never rehearsed", func(r *run) (bool, bool) {
			r.notes = []string{lab.UnknownNotePrefix + "out-of-scope job backfill is not modeled in the lab (role \"job\" not supported)"}
			return true, false
		}, false},
		{"N-V09", "lab pass, inventory unknown service", func(r *run) (bool, bool) {
			r.gaps = []compiler.ModelGap{{Subject: "service:audit-log", Reason: "service is not modeled"}}
			return true, false
		}, false},
		{"N-V10", "only infrastructure errors", func(r *run) (bool, bool) { setLab(r, infra, infra); return true, false }, false},
		{"N-V11", "infrastructure error and an unsafe observation", func(r *run) (bool, bool) { setLab(r, infra, unsafe); return true, false }, false},
		{"N-V12", "no candidate ran", func(r *run) (bool, bool) { setLab(r, "NOT_RUN", "NOT_RUN"); return true, false }, false},
		{"N-V13", "oracle could not decide (lab INCONCLUSIVE)", func(r *run) (bool, bool) { setLab(r, inconc); return true, false }, false},
		{"N-V14", "invalid planner input", func(r *run) (bool, bool) { r.plan.Verdict = "INVALID_INPUT"; return true, false }, false},
		{"N-V15", "no model plan exists", func(r *run) (bool, bool) {
			r.plan.Verdict, r.plan.Candidates = "NO_MODEL_PLAN", nil
			r.res.Candidates = []CandidateResult{{ID: "pr-author", Origin: "supplied", LabVerdict: "LAB_PASS", ModelVerdict: "MODEL_UNSAFE"}}
			return true, false
		}, false},
		{"N-V16", "model-only campaign (no lab)", func(r *run) (bool, bool) { return false, false }, false},
		{"N-V17", "no lab and only unknown-tainted model paths", func(r *run) (bool, bool) {
			r.plan.Candidates[0].Coverage = "MODEL_UNKNOWN"
			return false, false
		}, false},
		{"N-V18", "backfill partially failed and the rollback experiment failed (recovery UNSAFE)", func(r *run) (bool, bool) {
			r.res.Candidates[0].Recovery = []rehearsal.Recovery{{AfterSteps: 2, Verdict: domain.RecoveryUnsafe}}
			return true, false
		}, true},
		{"N-V19", "irreversible step without restore: recovery at the checkpoint UNKNOWN", func(r *run) (bool, bool) {
			r.res.Candidates[0].Recovery = []rehearsal.Recovery{{AfterSteps: 1, Verdict: domain.RecoveryRollbackTested}, {AfterSteps: 4, Verdict: domain.RecoveryUnknown}}
			return true, false
		}, true},
		{"N-V20", "rollback required but only roll-forward tested, no approved forward-only exception", func(r *run) (bool, bool) {
			r.res.Candidates[0].Recovery = []rehearsal.Recovery{{AfterSteps: 4, Verdict: domain.RecoveryForwardTested}}
			return true, false
		}, true},
		{"N-V21", "restore required but never tested", func(r *run) (bool, bool) {
			r.pol.Recovery.RequireRestoreTested = true
			return true, false
		}, true},
		{"N-V22", "forward-only approved but the policy forbids forward-only", func(r *run) (bool, bool) {
			r.pol.Recovery.AllowForwardOnly = false
			r.res.Candidates[0].Recovery = []rehearsal.Recovery{{AfterSteps: 4, Verdict: domain.RecoveryForwardTested}}
			return true, true
		}, true},
		{"N-V23", "no recovery experiment ran at all", func(r *run) (bool, bool) { r.res.Candidates[0].Recovery = nil; return true, false }, true},
		{"N-V24", "on-demand recovery trial with a lab pass", func(r *run) (bool, bool) {
			r.c.Trial = &TrialSpec{Parent: "cmp_parent", Candidate: "c1", Checkpoints: []int{1}}
			return true, false
		}, false},
		{"N-V25", "one candidate unsafe, the other passed on an unknown path", func(r *run) (bool, bool) {
			setLab(r, unsafe, "LAB_PASS")
			r.res.Candidates[1].Coverage = "MODEL_UNKNOWN"
			return true, false
		}, false},
		{"N-V26", "advisory gate with an unsafe observation", func(r *run) (bool, bool) {
			r.pol.Gate.Mode = "advisory"
			setLab(r, unsafe)
			return true, false
		}, false},
		{"N-V27", "lab pass of a non-model (AI-suggested) candidate only", func(r *run) (bool, bool) {
			r.res.Candidates[0].Origin = "ai"
			return true, false
		}, false},
	}
}

// RL-NFR-06, RL-FR-22, RL-T-09: known-negative lab outcomes (fake lab, no containers) never pass.
func TestNegativeSuiteVerdict(t *testing.T) {
	cases := verdictNegCases()
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			r := passingRun(t)
			labOK, forward := tc.setup(r)
			r.decide(labOK, forward)
			if r.res.Gate.Passed {
				t.Fatalf("%s: gate passed (%s): verdict %s gate %+v", tc.id, tc.why, r.res.Verdict, r.res.Gate)
			}
			if r.pol.Gate.Mode != "advisory" && r.res.Gate.ExitCode == policy.ExitOK {
				t.Fatalf("%s: strict gate exit 0 (%s)", tc.id, tc.why)
			}
			if !tc.gateOnly && (r.res.Verdict == domain.VerdictTestedPass || r.res.SelectedCandidate != nil) {
				t.Fatalf("%s: FALSE TESTED_PASS (%s)", tc.id, tc.why)
			}
			t.Logf("%s verdict=%s gate=%s", tc.id, r.res.Verdict, r.res.Gate.Outcome)
		})
	}
}

// The known-negative suite has at least 60 cases (benchmarks/README.md plan, RL-NFR-06).
func TestNegativeSuiteSize(t *testing.T) {
	n := len(modelNegCases()) + len(verdictNegCases()) + len(labNegCases)
	if n < 60 {
		t.Fatalf("known-negative suite has %d cases, want >= 60", n)
	}
	seen := map[string]bool{}
	for _, c := range modelNegCases() {
		if seen[c.id] {
			t.Fatalf("duplicate case id %s", c.id)
		}
		seen[c.id] = true
	}
	for _, c := range verdictNegCases() {
		if seen[c.id] {
			t.Fatalf("duplicate case id %s", c.id)
		}
		seen[c.id] = true
	}
}
