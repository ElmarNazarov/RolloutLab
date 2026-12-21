package campaign

// RolloutBench OSS scenarios (benchmarks/oss): real schema changes of open-source projects at pinned
// upstream commits, rehearsed with the statements of the old and the new revision (RL-NFR-06, RL-T-08,
// RL-T-23). The model-level test needs the planner binary; the lab test needs a Docker socket and
// the harness images (benchmarks/oss/build-images.sh).

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// ossDir is the RolloutBench scenario directory of a real open-source change (benchmarks/oss).
func ossDir(name string) string { return filepath.Join("..", "..", "benchmarks", "oss", name) }

// ossEngine is engine() with the scenario's project registered.
func ossEngine(t *testing.T, project string) *Engine {
	t.Helper()
	e := engine(t)
	rec, _ := storage.NewRecord(storage.KindProject, project, project, map[string]string{"name": project})
	rec.Project = project
	if err := e.Store.Put(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return e
}

// umamiBest is the order the planner finds for umami 05_add_visit_id split at its statements: add
// the nullable column, roll every replica, backfill, then SET NOT NULL once no v2.10.2 writer is left.
var umamiBest = []string{"migrate:add_visit_id", "deploy:api", "deploy:api", "migrate:backfill_visit_id", "migrate:visit_id_not_null"}

type ossCase struct {
	dir, project string
	verdict      domain.Verdict // campaign verdict of a model-only campaign
	best         []string       // the planner's MODEL_PASS order, nil when there must be none
	codeChange   bool           // CODE_CHANGE_REQUIRED expected
	gap          string         // subject of an expected coverage gap
}

var ossCases = []ossCase{
	// NOT NULL with backfill in one migration: the upstream order breaks v2.10.2 writers; split at
	// its statements the migration has a rolling order.
	{dir: "umami-visit-id", project: "oss-umami-visit-id", verdict: domain.VerdictModelOnly, best: umamiBest},
	// token -> token_hash: v2 inserts no token while token is NOT NULL, v1 needs token: no rolling
	// order exists with these statements; a code or migration change is required.
	{dir: "miniflux-api-key-hash", project: "oss-miniflux-api-key-hash", verdict: domain.VerdictModelUnsafe, codeChange: true},
	// Column rename and primary-key swap inside PL/pgSQL and a multi-action ALTER TABLE: not
	// interpretable statically, so the campaign is INCONCLUSIVE, never a pass. The model sees no
	// migration that creates identities.provider_id (the rename is in a DO block), so it also asks
	// for a code or migration change.
	{dir: "supabase-auth-identity-pk", project: "oss-supabase-auth-identity-pk", verdict: domain.VerdictInconclusive, codeChange: true, gap: "migration:identities_provider_id"},
}

// RL-NFR-06, RL-T-08, RL-T-23: on real open-source changes the upstream rollout order (the new
// container migrates, then the replicas roll) is MODEL_UNSAFE with a counterexample in every
// scenario; the planner proposes a passing order only where one exists (umami), reports
// CODE_CHANGE_REQUIRED where none does (miniflux) and stays INCONCLUSIVE where the migration is not
// interpretable (supabase auth). No model-only campaign passes a strict gate.
func TestOSSScenariosModel(t *testing.T) {
	for _, tc := range ossCases {
		t.Run(tc.dir, func(t *testing.T) {
			e := ossEngine(t, tc.project)
			ctx := context.Background()
			rel, err := e.ImportRelease(ctx, tc.project, ossDir(tc.dir), "release.yaml", "dev", nil)
			if err != nil {
				t.Fatal(err)
			}
			c, _, err := e.Start(ctx, tc.project, rel.ID, Options{Mode: "model"}, "dev")
			if err != nil {
				t.Fatal(err)
			}
			c = approveAll(t, e, c)
			if c, err = e.RunToCompletion(ctx, c.Project, c.ID); err != nil {
				t.Fatal(err)
			}
			res, err := e.Result(ctx, c)
			if err != nil {
				t.Fatalf("%v %+v", err, c.Error)
			}
			var passing [][]string
			var pr *CandidateResult
			for i, cr := range res.Candidates {
				t.Logf("candidate %s origin=%s model=%s actions=%v", cr.ID, cr.Origin, cr.ModelVerdict, cr.Actions)
				if cr.ModelVerdict == "MODEL_PASS" {
					passing = append(passing, cr.Actions)
				}
				if cr.ID == "pr-author" {
					pr = &res.Candidates[i]
				}
			}
			if pr == nil || pr.ModelVerdict != "MODEL_UNSAFE" || pr.Counterexample == nil {
				t.Fatalf("upstream order must be MODEL_UNSAFE with a counterexample: %+v", pr)
			}
			if c.Verdict != tc.verdict || res.Gate.Passed {
				t.Fatalf("verdict %s (want %s) gate %+v", c.Verdict, tc.verdict, res.Gate)
			}
			if tc.best == nil && len(passing) > 0 {
				t.Fatalf("no order may pass, got %v", passing)
			}
			if tc.best != nil && !slices.ContainsFunc(passing, func(a []string) bool { return slices.Equal(a, tc.best) }) {
				t.Fatalf("planner orders %v, want %v", passing, tc.best)
			}
			if tc.codeChange != (len(res.CodeChangeRequired) > 0) {
				t.Fatalf("code change required: %+v", res.CodeChangeRequired)
			}
			if tc.gap != "" && !slices.ContainsFunc(res.Coverage.Gaps, func(g compiler.CoverageGap) bool { return g.Subject == tc.gap }) {
				t.Fatalf("missing coverage gap %s: %+v", tc.gap, res.Coverage.Gaps)
			}
		})
	}
}

// RL-NFR-06: the vendored upstream files are byte-identical to the pinned upstream commits as
// recorded in each scenario's VENDORED manifest (fetch.sh re-checks them against upstream).
func TestOSSVendoredDigests(t *testing.T) {
	for _, tc := range ossCases {
		f, err := os.Open(filepath.Join(ossDir(tc.dir), "VENDORED"))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			parts := strings.Fields(line)
			if len(parts) != 4 {
				t.Fatalf("%s: malformed VENDORED line %q", tc.dir, line)
			}
			b, err := os.ReadFile(filepath.Join(ossDir(tc.dir), filepath.FromSlash(parts[2])))
			if err != nil {
				t.Fatal(err)
			}
			if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != parts[3] {
				t.Fatalf("%s: %s differs from upstream %s@%s", tc.dir, parts[2], parts[1], parts[0])
			}
			n++
		}
		_ = f.Close()
		if n == 0 {
			t.Fatalf("%s: empty VENDORED manifest", tc.dir)
		}
	}
}

// RL-T-08, RL-T-23, RL-NFR-06 (go/no-go on a real project): umami v2.10.2 -> v2.11.0. The final
// state passes (v2.11.0 on the migrated schema), the upstream order breaks the transition (v2.10.2
// replicas still insert page views without visit_id after SET NOT NULL) and is OBSERVED_UNSAFE in the
// lab, and the planner's alternative order is TESTED_PASS.
func TestDockerOSSUmamiGoNoGo(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket")
	}
	const project = "oss-umami-visit-id"
	e := ossEngine(t, project)
	rt, err := lab.NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	e.Runtime = func() (lab.Runtime, error) { return rt, nil }
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(ossDir("umami-visit-id"))); err != nil {
		t.Fatal(err)
	}
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pins := releases.Lock{Images: map[string]string{}}
	for _, im := range reg.Project.Images {
		ii, err := rt.C.ImageInspect(ctx, im.Image)
		if err != nil {
			t.Skip("scenario images not built (benchmarks/oss/build-images.sh): ", err)
		}
		pins.Images[im.Ref] = ii.ID
	}
	if err := releases.WriteLock(dir, pins); err != nil {
		t.Fatal(err)
	}
	wl := filepath.Join(dir, "workloads", "umami-send-v1.yaml")
	b, _ := os.ReadFile(wl)
	_ = os.WriteFile(wl, []byte(strings.ReplaceAll(strings.ReplaceAll(string(b), "perStep: 12", "perStep: 6"), "maxRps: 50", "maxRps: 200")), 0o644)
	rel, err := e.ImportRelease(ctx, project, dir, "release.yaml", "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := e.Start(ctx, project, rel.ID, Options{}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	c = approveAll(t, e, c)
	rctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	if c, err = e.RunToCompletion(rctx, c.Project, c.ID); err != nil {
		t.Fatal(err)
	}
	res, err := e.Result(ctx, c)
	if err != nil {
		t.Fatalf("%v state=%s err=%+v", err, c.State, c.Error)
	}
	var pr, sel *CandidateResult
	for i, cr := range res.Candidates {
		t.Logf("candidate %s origin=%s model=%s lab=%s actions=%v notes=%v", cr.ID, cr.Origin, cr.ModelVerdict, cr.LabVerdict, cr.Actions, cr.Notes)
		for _, rv := range cr.Recovery {
			t.Logf("  recovery@%d %s via %s", rv.AfterSteps, rv.Verdict, rv.Method)
		}
		if cr.ID == "pr-author" {
			pr = &res.Candidates[i]
		}
		if res.SelectedCandidate != nil && cr.ID == *res.SelectedCandidate {
			sel = &res.Candidates[i]
		}
	}
	t.Logf("verdict=%s gate=%+v negative=%s", c.Verdict, res.Gate, res.NegativeControl)
	if pr == nil || pr.LabVerdict != string(domain.VerdictObservedUnsafe) {
		t.Fatalf("upstream order must be OBSERVED_UNSAFE in the lab: %+v", pr)
	}
	if c.Verdict != domain.VerdictTestedPass || !res.Gate.Passed || sel == nil {
		t.Fatalf("verdict %s gate %+v", c.Verdict, res.Gate)
	}
	if sel.LabVerdict != string(domain.VerdictTestedPass) || !slices.Equal(sel.Actions, umamiBest) {
		t.Fatalf("selected %s lab=%s actions=%v, want TESTED_PASS %v", sel.ID, sel.LabVerdict, sel.Actions, umamiBest)
	}
}
