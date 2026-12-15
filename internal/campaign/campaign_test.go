package campaign

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

func engine(t *testing.T) *Engine {
	t.Helper()
	bin, err := compiler.FindPlanner()
	if err != nil {
		t.Skip("planner binary not built")
	}
	st, _ := storage.NewMemStore("")
	cas, err := storage.NewFSCAS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := bundle.LoadOrCreateSigner(filepath.Join(t.TempDir(), "signing.key"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rec, _ := storage.NewRecord(storage.KindProject, "demo-order", "demo-order", map[string]string{"name": "demo"})
	rec.Project = "demo-order"
	if err := st.Put(ctx, rec); err != nil {
		t.Fatal(err)
	}
	return &Engine{Store: st, CAS: cas, Planner: &compiler.Planner{Binary: bin, Timeout: time.Minute}, Signer: signer,
		Worker: "test-worker", LeaseTTL: 30 * time.Second, WorkDir: t.TempDir(), Version: "test"}
}

func approveAll(t *testing.T, e *Engine, c *Campaign) *Campaign {
	t.Helper()
	ctx := context.Background()
	for _, a := range c.PendingApproval {
		if err := e.Approve(ctx, c.Project, a.Resource, a.Digest, "reviewer@example.test", "reviewed"); err != nil {
			t.Fatal(err)
		}
	}
	c, _, err := e.Get(ctx, c.Project, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// RL-FR-25, RL-FR-27, RL-NFR-09, RL-T-09, RL-T-24: approvals gate the queue; idempotent creation; model-only campaigns
// never claim a lab pass; result and signed bundle are produced.
func TestModelOnlyCampaign(t *testing.T) {
	e := engine(t)
	ctx := context.Background()
	rel, err := e.ImportRelease(ctx, "demo-order", "../../examples/warehouse", "release.yaml", "dev@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, created, err := e.Start(ctx, "demo-order", rel.ID, Options{Mode: "model", IdempotencyKey: "k1"}, "dev@example.test")
	if err != nil || !created {
		t.Fatal(err)
	}
	if c.State != domain.StateWaitingApproval || len(c.PendingApproval) == 0 {
		t.Fatalf("state %s pending %d", c.State, len(c.PendingApproval))
	}
	again, created, err := e.Start(ctx, "demo-order", rel.ID, Options{Mode: "model", IdempotencyKey: "k1"}, "dev@example.test")
	if err != nil || created || again.ID != c.ID {
		t.Fatal("idempotency key did not deduplicate")
	}
	if _, _, err := e.Start(ctx, "demo-order", rel.ID, Options{Mode: "full", IdempotencyKey: "k1"}, "x"); err == nil {
		t.Fatal("idempotency key reused with other params accepted")
	}
	c = approveAll(t, e, c)
	if c.State != domain.StateQueued {
		t.Fatalf("after approval: %s", c.State)
	}
	c, err = e.RunToCompletion(ctx, c.Project, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.State != domain.StateCompleted || c.Verdict != domain.VerdictModelOnly {
		t.Fatalf("state %s verdict %s err %+v", c.State, c.Verdict, c.Error)
	}
	res, err := e.Result(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Gate.Passed || res.Gate.ExitCode != 4 {
		t.Fatalf("MODEL_ONLY must not pass a strict gate: %+v", res.Gate)
	}
	var supplied *CandidateResult
	for i := range res.Candidates {
		if res.Candidates[i].ID == "pr-author" {
			supplied = &res.Candidates[i]
		}
	}
	if supplied == nil || supplied.ModelVerdict != "MODEL_UNSAFE" || supplied.Counterexample == nil {
		t.Fatalf("pr-author: %+v", supplied)
	}
	br, zipb, err := e.Bundle(ctx, c.Project, c.BundleID)
	if err != nil {
		t.Fatal(err)
	}
	rep := bundle.Inspect(zipb, []string{br.KeyID}, time.Now())
	if !rep.Valid || !rep.Trusted || rep.Manifest.Verdict != "MODEL_ONLY" {
		t.Fatalf("bundle: %+v", rep.Problems)
	}
	if _, ok := rep.Files["inputs/rolloutlab.yaml"]; !ok {
		t.Fatal("inputs missing from bundle")
	}
	evs, _ := e.Store.Events(ctx, c.Project, c.ID, 0, 500)
	if len(evs) < 8 || evs[len(evs)-1].Type != "finished" {
		t.Fatalf("events: %d", len(evs))
	}
	for i := 1; i < len(evs); i++ {
		if evs[i].Seq <= evs[i-1].Seq {
			t.Fatal("events not ordered")
		}
	}
}

// Missing pins block a full campaign with WAITING_INPUT naming the next step (S7).
func TestWaitingInputAndCancel(t *testing.T) {
	e := engine(t)
	ctx := context.Background()
	rel, err := e.ImportRelease(ctx, "demo-order", "../../examples/warehouse", "release.yaml", "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := e.Start(ctx, "demo-order", rel.ID, Options{}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if c.State != domain.StateWaitingInput || !strings.Contains(c.WaitingFor[0].Need, "pin") {
		t.Fatalf("%s %+v", c.State, c.WaitingFor)
	}
	c, err = e.Cancel(ctx, c.Project, c.ID, "dev")
	if err != nil || c.State != domain.StateCancelled {
		t.Fatalf("cancel: %v %s", err, c.State)
	}
	if _, err := e.Cancel(ctx, c.Project, c.ID, "dev"); err == nil {
		t.Fatal("terminal campaign changed")
	}
}

// Worker crash: an expired lease mid-run is re-queued as a new attempt.
func TestLeaseRecovery(t *testing.T) {
	e := engine(t)
	ctx := context.Background()
	rel, _ := e.ImportRelease(ctx, "demo-order", "../../examples/warehouse", "release.yaml", "dev", nil)
	c, _, _ := e.Start(ctx, "demo-order", rel.ID, Options{Mode: "model"}, "dev")
	c = approveAll(t, e, c)
	c, err := e.mutate(ctx, c.Project, c.ID, func(x *Campaign) error {
		x.State = domain.StatePlanning
		x.Lease = &Lease{Worker: "dead", Until: domain.Now().Add(-time.Minute)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err = e.RunToCompletion(ctx, c.Project, c.ID)
	if err != nil || c.State != domain.StateCompleted || c.Attempt != 2 {
		t.Fatalf("%v %s attempt %d", err, c.State, c.Attempt)
	}
}

// Full lab campaign (S1): TESTED_PASS with rollback tested, strict gate passes, replay matches.
func TestFullCampaignAndReplay(t *testing.T) {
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
	// Copy the example and pin the locally built images.
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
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
			t.Skip("example images not built: ", err)
		}
		pins.Images[im.Ref] = ii.ID
	}
	if err := releases.WriteLock(dir, pins); err != nil {
		t.Fatal(err)
	}
	// Faster traffic for the test.
	wl := filepath.Join(dir, "workloads", "warehouse-flow-v1.yaml")
	b, _ := os.ReadFile(wl)
	_ = os.WriteFile(wl, []byte(strings.ReplaceAll(strings.ReplaceAll(string(b), "perStep: 12", "perStep: 6"), "maxRps: 50", "maxRps: 200")), 0o644)
	rel, err := e.ImportRelease(ctx, "demo-order", dir, "release.yaml", "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := e.Start(ctx, "demo-order", rel.ID, Options{}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	c = approveAll(t, e, c)
	rctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	c, err = e.RunToCompletion(rctx, c.Project, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Result(ctx, c)
	if err != nil {
		t.Fatalf("%v state=%s err=%+v", err, c.State, c.Error)
	}
	for _, cr := range res.Candidates {
		t.Logf("candidate %s origin=%s model=%s lab=%s notes=%v", cr.ID, cr.Origin, cr.ModelVerdict, cr.LabVerdict, cr.Notes)
		for _, rv := range cr.Recovery {
			t.Logf("  recovery@%d %s via %s", rv.AfterSteps, rv.Verdict, rv.Method)
		}
	}
	if c.Verdict != domain.VerdictTestedPass || !res.Gate.Passed || res.SelectedCandidate == nil {
		t.Fatalf("verdict %s gate %+v negative=%s", c.Verdict, res.Gate, res.NegativeControl)
	}
	// Replay the bundle on a fresh release built only from the bundle (RL-FR-27, RL-T-24).
	br, zipb, err := e.Bundle(ctx, c.Project, c.BundleID)
	if err != nil {
		t.Fatal(err)
	}
	rrel, spec, _, err := e.ImportBundleForReplay(ctx, "demo-order", zipb, []string{br.KeyID}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	rc, _, err := e.Start(ctx, "demo-order", rrel.ID, Options{Replay: spec}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	rc = approveAll(t, e, rc)
	rc, err = e.RunToCompletion(rctx, rc.Project, rc.ID)
	if err != nil {
		t.Fatal(err)
	}
	rres, err := e.Result(ctx, rc)
	if err != nil || rres.Replay == nil || !rres.Replay.Matches {
		t.Fatalf("replay: %v %+v", err, rres.Replay)
	}
	// RL-FR-29: on-demand recovery trials of the selected candidate after its first step re-run
	// the candidate and test recovery there; the trial reports it but never gates as pass.
	tc, err := e.StartRecoveryTrials(ctx, "demo-order", c.ID, *res.SelectedCandidate, []int{1}, "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	tc = approveAll(t, e, tc)
	tc, err = e.RunToCompletion(rctx, tc.Project, tc.ID)
	if err != nil {
		t.Fatal(err)
	}
	tres, err := e.Result(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	if tres.Trial == nil || tres.Verdict != domain.VerdictInconclusive || tres.Gate.Passed || tres.Gate.Outcome != "RECOVERY_TRIALS_ONLY" {
		t.Fatalf("trial result: verdict %s gate %+v", tres.Verdict, tres.Gate)
	}
	var tried *CandidateResult
	for i := range tres.Candidates {
		if tres.Candidates[i].ID == *res.SelectedCandidate {
			tried = &tres.Candidates[i]
		}
	}
	if tried == nil || len(tried.Recovery) != 1 || tried.Recovery[0].AfterSteps != 1 || tried.Recovery[0].Verdict == "" {
		t.Fatalf("trial recovery: %+v", tried)
	}
	t.Logf("trial recovery@1 %s via %s", tried.Recovery[0].Verdict, tried.Recovery[0].Method)
}
