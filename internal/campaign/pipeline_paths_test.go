package campaign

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
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal/rehearsaltest"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// replaceIn returns a WarehouseDir edit that rewrites exact substrings of one example file.
func replaceIn(t *testing.T, file string, pairs ...string) func(dir string) {
	return func(dir string) {
		for i := 0; i+1 < len(pairs); i += 2 {
			rehearsaltest.Replace(t, filepath.Join(dir, file), pairs[i], pairs[i+1])
		}
	}
}

// noSuppliedCandidates drops the supplied PR order, so the negative control is a model counterexample.
func noSuppliedCandidates(t *testing.T) func(dir string) {
	return func(dir string) {
		p := filepath.Join(dir, "release.yaml")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		i := strings.Index(s, "candidates:")
		j := strings.Index(s, "recovery:")
		if err := os.WriteFile(p, []byte(s[:i]+s[j:]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func candidate(res *Result, id string) *CandidateResult {
	for i := range res.Candidates {
		if res.Candidates[i].ID == id {
			return &res.Candidates[i]
		}
	}
	return nil
}

func hasNote(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func assertNotPass(t *testing.T, c *Campaign, res *Result) {
	t.Helper()
	if c.Verdict == domain.VerdictTestedPass || res.Verdict == domain.VerdictTestedPass || res.Gate.Passed || res.SelectedCandidate != nil {
		t.Fatalf("campaign passed: verdict %s/%s gate %+v selected %v", c.Verdict, res.Verdict, res.Gate, res.SelectedCandidate)
	}
}

// RL-NFR-01, §8.5: with maxCandidateRuns=1 the supplied PR order is not run (one run is reserved for
// the model candidates) and, when the first model candidate's lab never starts, the lower-ranked
// candidates are reported as not rehearsed. Infrastructure errors give INFRA_ERROR, never a pass.
func TestFakeLabCandidateRunBudget(t *testing.T) {
	e := engine(t)
	rt := &rehearsaltest.Runtime{UpErr: errInjected}
	c := fakeCampaign(t, e, rt, Options{}, replaceIn(t, "release.yaml", "maxCandidateRuns: 2", "maxCandidateRuns: 1"))
	c, res := runFake(t, e, c)
	assertNotPass(t, c, res)
	if c.Verdict != domain.VerdictInfraError {
		t.Fatalf("verdict %s, want INFRA_ERROR", c.Verdict)
	}
	if pr := candidate(res, "pr-author"); pr == nil || pr.LabVerdict != "NOT_RUN" || len(pr.Runs) != 0 {
		t.Fatalf("supplied candidate ran within a budget of one: %+v", pr)
	}
	runs, model := 0, 0
	for _, cr := range res.Candidates {
		runs += len(cr.Runs)
		if cr.Origin == "model" {
			model++
		}
	}
	if runs != 1 {
		t.Fatalf("%d lab runs with maxCandidateRuns=1", runs)
	}
	if model > 1 && !hasNote(res.Coverage.Untested, "candidates ranked 2+ not rehearsed (maxCandidateRuns=1)") {
		t.Fatalf("untested %v", res.Coverage.Untested)
	}
}

// §8.5, RL-T-09: when the lab run of the negative control (a model counterexample) hits an
// infrastructure error, oracle sensitivity is not shown: the negative control is INCONCLUSIVE, the
// passing candidate is downgraded to INCONCLUSIVE and the campaign does not pass.
func TestFakeLabNegativeControlInfraIsInconclusive(t *testing.T) {
	e := engine(t)
	// Up 1: primary run of the best model candidate, Up 2: its confirmation, Up 3+: negative control.
	rt := &rehearsaltest.Runtime{UpErr: errInjected, UpOK: 2}
	c, res := runFake(t, e, fakeCampaign(t, e, rt, Options{}, noSuppliedCandidates(t)))
	assertNotPass(t, c, res)
	if !strings.HasPrefix(res.NegativeControl, "INCONCLUSIVE:cx-") {
		t.Fatalf("negative control %q", res.NegativeControl)
	}
	downgraded := false
	for _, cr := range res.Candidates {
		if cr.LabVerdict == string(domain.VerdictTestedPass) {
			t.Fatalf("candidate %s TESTED_PASS without a detected negative control", cr.ID)
		}
		downgraded = downgraded || cr.LabVerdict == string(domain.VerdictInconclusive) && hasNote(cr.Notes, "oracle sensitivity not demonstrated")
	}
	if !downgraded || c.Verdict != domain.VerdictInconclusive {
		t.Fatalf("verdict %s candidates %+v", c.Verdict, res.Candidates)
	}
}

// RL-FR-21, §8.5: an approved step that fails in the lab (driver error, not an invariant) is recorded
// as a step-execution failure; it is not a detection by the oracle and the campaign does not pass.
func TestFakeLabStepFailureIsNotAPass(t *testing.T) {
	e := engine(t)
	rt := &rehearsaltest.Runtime{FailSQL: "DROP COLUMN status"}
	c, res := runFake(t, e, fakeCampaign(t, e, rt, Options{}, nil))
	assertNotPass(t, c, res)
	step := false
	for _, cr := range res.Candidates {
		for _, r := range cr.Runs {
			if r.FirstFail != nil && r.FirstFail.Invariant == "step-execution" {
				step = r.Failure != "" && r.FirstFail.Detail == r.Failure
			}
		}
	}
	if !step {
		t.Fatalf("no step-execution failure recorded: %+v", res.Candidates)
	}
	if strings.HasPrefix(res.NegativeControl, "DETECTED:") {
		t.Fatalf("a step failure counted as oracle detection: %s", res.NegativeControl)
	}
}

// cancelOnUp cancels its campaign when the first lab is provisioned.
type cancelOnUp struct {
	*rehearsaltest.Runtime
	once   sync.Once
	cancel func()
}

func (r *cancelOnUp) Up(ctx context.Context, m lab.Manifest) (*lab.Lab, error) {
	r.once.Do(r.cancel)
	return r.Runtime.Up(ctx, m)
}

// RL-FR-22, RL-NFR-10: a cancel that arrives while a lab run is in progress ends the campaign
// CANCELLED and INCONCLUSIVE: no candidate is selected, no bundle represents it, no lab is left open.
func TestFakeLabCancelDuringRehearsal(t *testing.T) {
	e := engine(t)
	inner := &rehearsaltest.Runtime{}
	rt := &cancelOnUp{Runtime: inner}
	c := fakeCampaign(t, e, rt, Options{}, nil)
	rt.cancel = func() {
		if _, err := e.Cancel(context.Background(), c.Project, c.ID, "reviewer@example.test"); err != nil {
			t.Error(err)
		}
	}
	c = drive(t, e, c)
	if c.State != domain.StateCancelled || c.Verdict != domain.VerdictInconclusive || c.BundleID != "" {
		t.Fatalf("state %s verdict %s bundle %q", c.State, c.Verdict, c.BundleID)
	}
	assertSettledHonestly(t, e, c)
	sawCancelling := false
	for _, h := range c.History {
		sawCancelling = sawCancelling || h.To == domain.StateCancelling
	}
	if !sawCancelling {
		t.Fatalf("history %+v", c.History)
	}
	if inner.Open() != 0 {
		t.Fatalf("%d labs left open after cancel", inner.Open())
	}
}

// RL-FR-25: a full campaign on an engine without any lab runtime is decided from the model alone:
// MODEL_ONLY with the gap disclosed, never a pass of the strict gate, and the bundle records that no
// lab executed.
func TestFakeLabNoRuntimeConfiguredIsModelOnly(t *testing.T) {
	e := engine(t)
	c := fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, nil)
	e.Runtime = nil
	c, res := runFake(t, e, c)
	assertNotPass(t, c, res)
	if c.Verdict != domain.VerdictModelOnly || !hasNote(res.Coverage.Untested, "no lab runtime configured") || res.LabRuntime != "" {
		t.Fatalf("verdict %s runtime %q untested %v", c.Verdict, res.LabRuntime, res.Coverage.Untested)
	}
	br, _, err := e.Bundle(context.Background(), c.Project, c.BundleID)
	if err != nil {
		t.Fatal(err)
	}
	if br.Manifest.Environment["runtime"] != "none" || br.Manifest.Verdict != string(domain.VerdictModelOnly) {
		t.Fatalf("bundle environment %v verdict %s", br.Manifest.Environment, br.Manifest.Verdict)
	}
}

// RL-NFR-06: a planner that cannot run fails the campaign; nothing is stored as evidence.
func TestFakeLabPlannerUnavailableFails(t *testing.T) {
	e := engine(t)
	c := fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, nil)
	e.Planner = &compiler.Planner{Binary: filepath.Join(t.TempDir(), "no-such-planner"), Timeout: time.Minute}
	c = drive(t, e, c)
	if c.State != domain.StateFailed || c.Verdict == domain.VerdictTestedPass || c.Error == nil || c.BundleID != "" {
		t.Fatalf("state %s verdict %s error %+v bundle %q", c.State, c.Verdict, c.Error, c.BundleID)
	}
	assertSettledHonestly(t, e, c)
}

// RL-FR-10, RL-FR-26: an AI-suggested invariant listed in the release does not wait for approval and
// does not take part in the verdict until a reviewer approves it: it is reported as excluded.
func TestFakeLabAISuggestedInvariantIsExcluded(t *testing.T) {
	e := engine(t)
	c := fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, replaceIn(t, "release.yaml",
		"shipping-status-complete-v1]", "shipping-status-complete-v1, ai-suggested-unique-sku-v1]"))
	for _, a := range c.PendingApproval {
		if strings.Contains(a.Resource, "ai-suggested") {
			t.Fatalf("AI-suggested invariant is a pending approval: %+v", c.PendingApproval)
		}
	}
	c, res := runFake(t, e, c)
	excluded := false
	for _, x := range res.Coverage.Excluded {
		excluded = excluded || x.Kind == "invariant" && x.Ref == "ai-suggested-unique-sku-v1"
	}
	if !excluded {
		t.Fatalf("excluded %+v", res.Coverage.Excluded)
	}
	if c.Verdict != domain.VerdictTestedPass {
		t.Fatalf("an unapproved AI-suggested invariant changed the verdict: %s", c.Verdict)
	}
}

// RL-FR-29: spec checkpoints outside 1..len(actions) are ignored; recovery is tested only at the
// valid ones.
func TestFakeLabCheckpointsOutsidePlanIgnored(t *testing.T) {
	e := engine(t)
	c, res := runFake(t, e, fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, replaceIn(t, "release.yaml",
		"checkpoints: [2, 4]", "checkpoints: [0, 2, 4, 99]")))
	if res.SelectedCandidate == nil {
		t.Fatalf("verdict %s", c.Verdict)
	}
	sel := candidate(res, *res.SelectedCandidate)
	var ks []int
	for _, rv := range sel.Recovery {
		ks = append(ks, rv.AfterSteps)
	}
	if len(ks) != 2 || ks[0] != 2 || ks[1] != 4 {
		t.Fatalf("recovery checkpoints %v", ks)
	}
}

// RL-FR-29, RL-FR-25: under an approved advisory policy recovery trials still never pass the gate:
// the outcome is ADVISORY_RECOVERY_TRIALS_ONLY with exit 0 and an INCONCLUSIVE verdict.
func TestFakeLabAdvisoryRecoveryTrialsNeverPass(t *testing.T) {
	e := engine(t)
	c := fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, replaceIn(t, "policies/test-only-v1.yaml", "mode: strict", "mode: advisory"))
	ctx := context.Background()
	rel, err := e.GetRelease(ctx, c.Project, c.Release)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Approve(ctx, c.Project, PolicyResource("test-only-v1"), rel.Resolved.Inputs.Policy, "reviewer@example.test", "advisory"); err != nil {
		t.Fatal(err)
	}
	c, res := runFake(t, e, c)
	if res.Gate.Mode != "advisory" || res.SelectedCandidate == nil {
		t.Fatalf("gate %+v verdict %s", res.Gate, c.Verdict)
	}
	tc, err := e.StartRecoveryTrials(ctx, c.Project, c.ID, *res.SelectedCandidate, []int{2}, "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	_, tres := runFake(t, e, approveAll(t, e, tc))
	if tres.Gate.Passed || tres.Verdict != domain.VerdictInconclusive || tres.Gate.Outcome != "ADVISORY_RECOVERY_TRIALS_ONLY" || tres.Gate.ExitCode != policy.ExitOK || tres.SelectedCandidate != nil {
		t.Fatalf("advisory trial result: verdict %s gate %+v", tres.Verdict, tres.Gate)
	}
}

// RL-FR-27, RL-NFR-14: release inputs whose paths fall outside the bundle entry alphabet are stored
// as encoded entries with a signed path map, extracted back to their original paths on replay, and
// the replay matches the original campaign.
func TestFakeLabEncodedInputPathsReplay(t *testing.T) {
	e := engine(t)
	c, _ := runFake(t, e, fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, "app", "v2", "release notes.txt"), []byte("notes"), 0o644); err != nil {
			t.Fatal(err)
		}
	}))
	ctx := context.Background()
	br, zipb, err := e.Bundle(ctx, c.Project, c.BundleID)
	if err != nil {
		t.Fatal(err)
	}
	encoded := false
	for _, f := range br.Manifest.Files {
		encoded = encoded || f.Path == inputsMapFile
	}
	if !encoded {
		t.Fatalf("no %s in the bundle: %+v", inputsMapFile, br.Manifest.Files)
	}
	rrel, spec, _, err := e.ImportBundleForReplay(ctx, c.Project, zipb, []string{br.KeyID}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rrel.Snapshot["app/v2/release notes.txt"]; !ok {
		t.Fatalf("encoded input not restored: %v", rrel.Snapshot)
	}
	rc, _, err := e.Start(ctx, c.Project, rrel.ID, Options{Replay: spec}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	_, rres := runFake(t, e, approveAll(t, e, rc))
	if rres.Replay == nil || !rres.Replay.Matches {
		t.Fatalf("replay %+v", rres.Replay)
	}
}

// RL-FR-22: an interrupted campaign whose override result cannot be stored drops the reference to
// the earlier (passing) result instead of leaving it on the record.
func TestOverrideStoreFailureDropsEarlierResult(t *testing.T) {
	e, p := faultEngine(t)
	c, res := runFake(t, e, fakeCampaign(t, e, &rehearsaltest.Runtime{}, Options{}, nil))
	if !res.Gate.Passed {
		t.Fatalf("verdict %s", c.Verdict)
	}
	ctx := context.Background()
	// Pretend the run was interrupted while PACKAGING with its result already stored.
	live, err := e.mutate(ctx, c.Project, c.ID, func(x *Campaign) error {
		x.History = append(x.History, Transition{From: x.State, To: domain.StatePackaging, At: domain.Now()})
		x.State, x.Verdict = domain.StatePackaging, domain.VerdictPending
		x.Lease = &Lease{Worker: e.Worker, Until: domain.Now().Add(time.Minute)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &run{e: e, c: live, rel: nil, pol: policy.Builtin(), res: res, fence: fence{worker: e.Worker, attempt: live.Attempt}}
	p.armMatch("CAS.Put", "storeResult:\\d+<pipeline\\.go:override:")
	r.override(ctx, domain.StateFailed, "interrupted")
	if !p.wasFired() {
		t.Fatal("fault did not fire")
	}
	got, _, err := e.Get(ctx, c.Project, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ResultDigest != "" || got.Summary != nil || got.BundleID != "" {
		t.Fatalf("earlier result kept: digest %q summary %+v bundle %q", got.ResultDigest, got.Summary, got.BundleID)
	}
	assertRevoked(t, e, c.BundleID)
	_ = storage.KindBundle
}
