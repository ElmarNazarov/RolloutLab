package campaign

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-35, RL-FR-27: the campaign result names the lab runtime implementation that ran its
// rehearsals (docker or kube), so evidence says where it was produced; a lab that never came up is
// still INFRA_ERROR, never a pass, and a model-only campaign names none.
func TestResultRecordsLabRuntime(t *testing.T) {
	e := engine(t)
	rt := &countingRuntime{failUp: true}
	e.Runtime = func() (lab.Runtime, error) { return rt, nil }
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pins := releases.Lock{Images: map[string]string{}}
	for i, im := range reg.Project.Images {
		pins.Images[im.Ref] = "sha256:" + strings.Repeat(string(rune('a'+i)), 64)
	}
	if err := releases.WriteLock(dir, pins); err != nil {
		t.Fatal(err)
	}
	rel, err := e.ImportRelease(ctx, "demo-order", dir, "release.yaml", "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := e.Start(ctx, "demo-order", rel.ID, Options{}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	c = approveAll(t, e, c)
	rctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if c, err = e.RunToCompletion(rctx, c.Project, c.ID); err != nil {
		t.Fatal(err)
	}
	res, err := e.Result(ctx, c)
	if err != nil {
		t.Fatalf("%v state=%s err=%+v", err, c.State, c.Error)
	}
	if res.LabRuntime != "counting" {
		t.Fatalf("result labRuntime %q, want the runtime that ran (counting)", res.LabRuntime)
	}
	if c.Verdict == domain.VerdictTestedPass || res.Gate.Passed {
		t.Fatalf("labs that never came up passed: %s", c.Verdict)
	}

	m, _, err := e.Start(ctx, "demo-order", rel.ID, Options{Mode: "model"}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	m = approveAll(t, e, m)
	if m, err = e.RunToCompletion(rctx, m.Project, m.ID); err != nil {
		t.Fatal(err)
	}
	mres, err := e.Result(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if mres.LabRuntime != "" {
		t.Fatalf("model-only result names lab runtime %q", mres.LabRuntime)
	}
}
