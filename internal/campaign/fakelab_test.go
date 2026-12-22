package campaign

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal/rehearsaltest"
)

// fakeCampaign imports the warehouse example on the in-memory lab runtime and starts an approved
// campaign with opt.
func fakeCampaign(t *testing.T, e *Engine, rt lab.Runtime, opt Options, edit func(dir string)) *Campaign {
	t.Helper()
	e.Runtime = func() (lab.Runtime, error) { return rt, nil }
	ctx := context.Background()
	rel, err := e.ImportRelease(ctx, "demo-order", rehearsaltest.WarehouseDir(t, edit), "release.yaml", "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := e.Start(ctx, "demo-order", rel.ID, opt, "dev")
	if err != nil {
		t.Fatal(err)
	}
	return approveAll(t, e, c)
}

func runFake(t *testing.T, e *Engine, c *Campaign) (*Campaign, *Result) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	c, err := e.RunToCompletion(ctx, c.Project, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Result(context.Background(), c)
	if err != nil {
		t.Fatalf("%v state=%s err=%+v", err, c.State, c.Error)
	}
	return c, res
}

// RL-FR-12, RL-FR-22, RL-FR-27, RL-FR-29, RL-T-24, RL-NFR-17: a full campaign on the in-memory lab
// (no container engine): the supplied PR order is the detected negative control, the model-best
// candidate passes twice, recovery is tested at the spec checkpoints, the strict gate passes, the
// bundle replays to a matching result, and on-demand recovery trials never gate as pass.
func TestFakeLabFullCampaign(t *testing.T) {
	e := engine(t)
	rt := &rehearsaltest.Runtime{}
	c := fakeCampaign(t, e, rt, Options{}, nil)
	c, res := runFake(t, e, c)
	for _, cr := range res.Candidates {
		t.Logf("candidate %s origin=%s model=%s lab=%s runs=%d notes=%v", cr.ID, cr.Origin, cr.ModelVerdict, cr.LabVerdict, len(cr.Runs), cr.Notes)
		for _, rv := range cr.Recovery {
			t.Logf("  recovery@%d %s via %s", rv.AfterSteps, rv.Verdict, rv.Method)
		}
	}
	if c.Verdict != domain.VerdictTestedPass || !res.Gate.Passed || res.SelectedCandidate == nil || res.LabRuntime != "fake" {
		t.Fatalf("verdict %s gate %+v negative=%s untested=%v", c.Verdict, res.Gate, res.NegativeControl, res.Coverage.Untested)
	}
	if res.NegativeControl != "DETECTED:pr-author" {
		t.Fatalf("negative control %s", res.NegativeControl)
	}
	if rt.Open() != 0 {
		t.Fatalf("%d labs left open", rt.Open())
	}
	ctx := context.Background()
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
	_, rres := runFake(t, e, rc)
	if rres.Replay == nil || !rres.Replay.Matches {
		t.Fatalf("replay: %+v", rres.Replay)
	}

	tc, err := e.StartRecoveryTrials(ctx, "demo-order", c.ID, *res.SelectedCandidate, []int{1}, "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	tc = approveAll(t, e, tc)
	_, tres := runFake(t, e, tc)
	if tres.Trial == nil || tres.Verdict != domain.VerdictInconclusive || tres.Gate.Passed || tres.Gate.Outcome != "RECOVERY_TRIALS_ONLY" {
		t.Fatalf("trial result: verdict %s gate %+v", tres.Verdict, tres.Gate)
	}
	var tried *CandidateResult
	for i := range tres.Candidates {
		if tres.Candidates[i].ID == *res.SelectedCandidate {
			tried = &tres.Candidates[i]
		}
	}
	if tried == nil || len(tried.Recovery) != 1 || tried.Recovery[0].AfterSteps != 1 || tried.Recovery[0].Verdict != domain.RecoveryRollbackTested {
		t.Fatalf("trial recovery: %+v", tried)
	}
}

// RL-NFR-06, RL-NFR-17: when every lab fails to start the campaign never passes: runs are INFRA,
// no candidate is selected, the negative control is not claimed.
func TestFakeLabCampaignInfra(t *testing.T) {
	e := engine(t)
	rt := &rehearsaltest.Runtime{UpErr: errors.New("engine unavailable")}
	c := fakeCampaign(t, e, rt, Options{}, nil)
	c, res := runFake(t, e, c)
	if c.Verdict == domain.VerdictTestedPass || res.Gate.Passed || res.SelectedCandidate != nil {
		t.Fatalf("verdict %s gate %+v", c.Verdict, res.Gate)
	}
	for _, cr := range res.Candidates {
		for _, r := range cr.Runs {
			if r.Status != string(domain.VerdictInfraError) {
				t.Fatalf("run %+v", r)
			}
		}
	}
}

// RL-FR-25: a lab runtime that cannot be created leaves the campaign untested in the lab.
func TestFakeLabCampaignRuntimeUnavailable(t *testing.T) {
	e := engine(t)
	c := fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, nil)
	e.Runtime = func() (lab.Runtime, error) { return nil, errors.New("no docker") }
	c, res := runFake(t, e, c)
	if c.Verdict == domain.VerdictTestedPass || res.Gate.Passed {
		t.Fatalf("verdict %s", c.Verdict)
	}
	found := false
	for _, u := range res.Coverage.Untested {
		if u == "lab runtime unavailable: no docker" {
			found = true
		}
	}
	if !found {
		t.Fatalf("untested %v", res.Coverage.Untested)
	}
}

// RL-FR-21, §8.5: a candidate whose confirmation run does not repeat the first pass is classified
// flaky/INCONCLUSIVE and never selected.
func TestFakeLabCampaignFlakyConfirmation(t *testing.T) {
	e := engine(t)
	// Up 1: supplied PR order, Up 2: primary run of the model candidate, Up 3: its confirmation.
	rt := &rehearsaltest.Runtime{UpErr: errors.New("engine restarted"), UpOK: 2}
	c, res := runFake(t, e, fakeCampaign(t, e, rt, Options{}, nil))
	if c.Verdict == domain.VerdictTestedPass || res.Gate.Passed || res.SelectedCandidate != nil {
		t.Fatalf("verdict %s gate %+v", c.Verdict, res.Gate)
	}
	flaky := false
	for _, cr := range res.Candidates {
		for _, n := range cr.Notes {
			if strings.Contains(n, "confirmation run did not match the first pass (INFRA_ERROR)") {
				flaky = cr.LabVerdict == string(domain.VerdictInconclusive)
			}
		}
	}
	if !flaky {
		t.Fatalf("candidates %+v", res.Candidates)
	}
}

// §8.5, RL-FR-22: without supplied candidates the negative control is a model counterexample run in
// the lab, and without spec checkpoints recovery is tested just before and after the first
// irreversible step.
func TestFakeLabCampaignCounterexampleControl(t *testing.T) {
	e := engine(t)
	rt := &rehearsaltest.Runtime{}
	c, res := runFake(t, e, fakeCampaign(t, e, rt, Options{}, func(dir string) {
		p := filepath.Join(dir, "release.yaml")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		s = s[:strings.Index(s, "candidates:")]
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}))
	t.Logf("verdict %s negative %s", c.Verdict, res.NegativeControl)
	if res.SelectedCandidate == nil {
		t.Fatalf("no candidate selected: %s %v", c.Verdict, res.Coverage.Untested)
	}
	// The lab oracle observes the model counterexample (an old replica writing without the backfilled
	// column after the contract): the negative control is detected.
	if !strings.HasPrefix(res.NegativeControl, "DETECTED:cx-") {
		t.Fatalf("negative control %q", res.NegativeControl)
	}
	if res.NegativeControl == "DETECTED:pr-author" {
		t.Fatal("no supplied candidate exists")
	}
	var sel *CandidateResult
	for i := range res.Candidates {
		if res.Candidates[i].ID == *res.SelectedCandidate {
			sel = &res.Candidates[i]
		}
	}
	if sel == nil || sel.FirstIrreversibleIdx == nil || len(sel.Recovery) != 2 {
		t.Fatalf("selected %+v", sel)
	}
	b := *sel.FirstIrreversibleIdx
	if sel.Recovery[0].AfterSteps != b || sel.Recovery[1].AfterSteps != b+1 {
		t.Fatalf("default checkpoints %d,%d around barrier %d", sel.Recovery[0].AfterSteps, sel.Recovery[1].AfterSteps, b)
	}
	if c.Verdict == domain.VerdictTestedPass && !strings.HasPrefix(res.NegativeControl, "DETECTED:") {
		t.Fatalf("TESTED_PASS without a detected negative control: %s", res.NegativeControl)
	}
}

// RL-FR-29: recovery trials for a candidate that is not in the plan, or whose actions changed, run
// nothing; a reference run that does not pass leaves recovery untested; a trial without checkpoints
// tests the default ones. None of them gates as pass.
func TestFakeLabRecoveryTrialEdges(t *testing.T) {
	e := engine(t)
	rt := &rehearsaltest.Runtime{}
	c, res := runFake(t, e, fakeCampaign(t, e, rt, Options{}, nil))
	if res.SelectedCandidate == nil {
		t.Fatalf("no selected candidate: %s", c.Verdict)
	}
	sel := *res.SelectedCandidate
	ctx := context.Background()
	start := func(tr *TrialSpec) *Result {
		t.Helper()
		tc, _, err := e.Start(ctx, "demo-order", c.Release, Options{Mode: "full", Trial: tr}, "dev")
		if err != nil {
			t.Fatal(err)
		}
		_, tres := runFake(t, e, approveAll(t, e, tc))
		if tres.Gate.Passed {
			t.Fatalf("trial gated as pass: %+v", tres.Gate)
		}
		return tres
	}
	untested := func(r *Result, want string) {
		t.Helper()
		for _, u := range r.Coverage.Untested {
			if strings.Contains(u, want) {
				return
			}
		}
		t.Fatalf("untested %v lacks %q", r.Coverage.Untested, want)
	}
	untested(start(&TrialSpec{Parent: c.ID, Candidate: "nope", Checkpoints: []int{1}}), "is not a model candidate of this plan")
	untested(start(&TrialSpec{Parent: c.ID, Candidate: sel, Checkpoints: []int{1}, Actions: []string{"deploy:api"}}), "has different actions than in campaign")

	def := start(&TrialSpec{Parent: c.ID, Candidate: sel})
	for _, cr := range def.Candidates {
		if cr.ID == sel && len(cr.Recovery) == 0 {
			t.Fatalf("default trial checkpoints: %+v", cr)
		}
	}

	e.Runtime = func() (lab.Runtime, error) {
		return &rehearsaltest.Runtime{UpErr: errors.New("engine unavailable")}, nil
	}
	ref := start(&TrialSpec{Parent: c.ID, Candidate: sel, Checkpoints: []int{1}})
	for _, cr := range ref.Candidates {
		if cr.ID == sel && (len(cr.Recovery) != 0 || len(cr.Notes) == 0 || !strings.Contains(cr.Notes[len(cr.Notes)-1], "the reference run did not pass (INFRA_ERROR)")) {
			t.Fatalf("reference failure: %+v", cr)
		}
	}
}

// RL-FR-25, RL-T-24: the gate input of a stored campaign uses the release's policy and the tested
// recovery verdicts of the selected candidate; a campaign whose release is gone has none.
func TestFakeLabCampaignGateInput(t *testing.T) {
	e := engine(t)
	c, res := runFake(t, e, fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, nil))
	ctx := context.Background()
	pol, in, err := e.CampaignGateInput(ctx, c, res)
	if err != nil {
		t.Fatal(err)
	}
	if in.Verdict != domain.VerdictTestedPass || len(in.Recovery) != 2 || in.ForwardOnlyOK || !in.SignatureValid {
		t.Fatalf("gate input %+v", in)
	}
	if d := pol.Decide(in); !d.Passed {
		t.Fatalf("decision %+v", d)
	}
	gone := *c
	gone.Release = "rel_missing"
	if _, _, err := e.CampaignGateInput(ctx, &gone, res); err == nil {
		t.Fatal("missing release accepted")
	}
}

// RL-NFR-10: the worker loop dispatches the outbox and runs queued campaigns until its context ends.
func TestFakeLabWorkLoop(t *testing.T) {
	e := engine(t)
	c := fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	done := make(chan struct{})
	go func() { e.Work(ctx, 20*time.Millisecond); close(done) }()
	for {
		got, _, err := e.Get(context.Background(), c.Project, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State.Terminal() {
			if got.Verdict != domain.VerdictTestedPass {
				t.Fatalf("verdict %s", got.Verdict)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal("campaign did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

// RL-FR-27: a replay whose bundle claims a different IR, verdict, inputs or plan does not match, and
// every difference is reported.
func TestFakeLabReplayMismatch(t *testing.T) {
	e := engine(t)
	c, _ := runFake(t, e, fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, nil))
	ctx := context.Background()
	br, zipb, err := e.Bundle(ctx, c.Project, c.BundleID)
	if err != nil {
		t.Fatal(err)
	}
	rrel, spec, _, err := e.ImportBundleForReplay(ctx, "demo-order", zipb, []string{br.KeyID}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	bad := *spec
	bad.IRDigest, bad.Verdict, bad.ReleaseSpecDigest, bad.ReleaseDigest = "sha256:other", "OBSERVED_UNSAFE", "sha256:spec", "sha256:rel"
	bad.Actions = []string{"deploy:api"}
	rc, _, err := e.Start(ctx, "demo-order", rrel.ID, Options{Replay: &bad}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	_, rres := runFake(t, e, approveAll(t, e, rc))
	if rres.Replay == nil || rres.Replay.Matches || rres.Replay.IRDigestMatch || rres.Replay.VerdictMatch || rres.Replay.InputsMatch || rres.Replay.PlanMatch || len(rres.Replay.Differences) != 5 {
		t.Fatalf("replay report %+v", rres.Replay)
	}
}
