package campaign

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// labNegCase is a known-negative case that runs a full campaign against real containers on the
// isolated lab network (RL-NFR-06). Kept small: each case is one campaign on the Compose + PostgreSQL
// lab profile.
type labNegCase struct {
	id, why string
	variant string // overlay under testdata/negative ("" = unmodified example)
	release string // release file of the fixture
}

var labNegCases = []labNegCase{
	{id: "N-L01", why: "backfill without a NULL fallback on legacy NULL rows (release-negative-nulls.yaml)", release: "release-negative-nulls.yaml"},
}

// labFixture copies the example (plus overlay), pins the locally built images and speeds up traffic.
func labFixture(t *testing.T, rt *lab.DockerRuntime, variant string) string {
	t.Helper()
	ctx := context.Background()
	dir := negFixture(t, variant, mustRead(t, "../../examples/warehouse/release.yaml"))
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pins := releases.Lock{Images: map[string]string{}}
	for _, im := range reg.Project.Images {
		ii, err := rt.C.ImageInspect(ctx, im.Image)
		if err != nil {
			t.Skip("example images not built: ", err)
		}
		pins.Images[im.Ref] = ii.ID
	}
	if err := releases.WriteLock(dir, pins); err != nil {
		t.Fatal(err)
	}
	wl := filepath.Join(dir, "workloads", "warehouse-flow-v1.yaml")
	b, _ := os.ReadFile(wl)
	_ = os.WriteFile(wl, []byte(strings.ReplaceAll(strings.ReplaceAll(string(b), "perStep: 12", "perStep: 6"), "maxRps: 50", "maxRps: 200")), 0o644)
	return dir
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// RL-NFR-06, RL-T-09: lab-level known negatives run as full campaigns never pass.
func TestNegativeSuiteLab(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket")
	}
	e := engine(t)
	rt, err := lab.NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	e.Runtime = func() (lab.Runtime, error) { return rt, nil }
	ctx := context.Background()
	for _, tc := range labNegCases {
		t.Run(tc.id, func(t *testing.T) {
			dir := labFixture(t, rt, tc.variant)
			rel, err := e.ImportRelease(ctx, testProject, dir, tc.release, "dev", nil)
			if err != nil {
				t.Fatal(err)
			}
			c, _, err := e.Start(ctx, testProject, rel.ID, Options{}, "dev")
			if err != nil {
				t.Fatal(err)
			}
			c = approveAll(t, e, c)
			rctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
			defer cancel()
			if c, err = e.RunToCompletion(rctx, c.Project, c.ID); err != nil {
				t.Fatal(err)
			}
			res, err := e.Result(ctx, c)
			if err != nil {
				t.Fatalf("%v state=%s err=%+v", err, c.State, c.Error)
			}
			for _, cr := range res.Candidates {
				t.Logf("candidate %s origin=%s model=%s lab=%s notes=%v", cr.ID, cr.Origin, cr.ModelVerdict, cr.LabVerdict, cr.Notes)
			}
			if c.Verdict == domain.VerdictTestedPass || res.Gate.Passed || res.SelectedCandidate != nil {
				t.Fatalf("%s: FALSE TESTED_PASS (%s): gate %+v", tc.id, tc.why, res.Gate)
			}
			t.Logf("%s verdict=%s gate=%s negative=%s", tc.id, c.Verdict, res.Gate.Outcome, res.NegativeControl)
		})
	}
}
