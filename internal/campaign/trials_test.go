package campaign

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// RL-FR-29: a recovery-trials campaign only re-tests recovery of one candidate; it never selects a
// candidate and never gates as pass, even when the candidate passed the lab and recovery tested.
func TestRecoveryTrialsNeverGatePass(t *testing.T) {
	r := passingRun(t)
	r.c.Trial = &TrialSpec{Parent: "cmp_parent", Candidate: "c1", Checkpoints: []int{1}}
	r.decide(true, false)
	if r.res.Verdict == domain.VerdictTestedPass || r.res.Gate.Passed || r.res.SelectedCandidate != nil {
		t.Fatalf("recovery trials gated as pass: %s %+v", r.res.Verdict, r.res.Gate)
	}
	if r.res.Verdict != domain.VerdictInconclusive || r.res.Gate.Outcome != "RECOVERY_TRIALS_ONLY" {
		t.Fatalf("verdict %s outcome %s", r.res.Verdict, r.res.Gate.Outcome)
	}
	if r.res.Trial == nil || r.res.Trial.Candidate != "c1" || len(r.res.Candidates[0].Recovery) != 1 {
		t.Fatalf("trial result: %+v", r.res)
	}
}

// putResult stores a finished campaign with a result that lists one candidate of n actions.
func putResult(t *testing.T, e *Engine, rel *Release, state domain.CampaignState, mode string, actions int) *Campaign {
	t.Helper()
	ctx := context.Background()
	acts := make([]string, actions)
	for i := range acts {
		acts[i] = "step"
	}
	res := Result{ResultVersion: ResultVersion, Project: testProject, Release: rel.ID, State: state, Verdict: domain.VerdictTestedPass,
		Candidates: []CandidateResult{{ID: "c1", Origin: "model", Actions: acts, Recovery: []rehearsal.Recovery{}}}}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	d, err := storage.PutBytes(ctx, e.CAS, b)
	if err != nil {
		t.Fatal(err)
	}
	return putCampaign(t, e, &Campaign{Release: rel.ID, State: state, Verdict: domain.VerdictTestedPass, Mode: mode, ResultDigest: d})
}

// RL-FR-29: recovery trials start only from a finished campaign with a stored result, for one of
// its candidates, at checkpoints inside that candidate's step range; they run in the lab.
func TestStartRecoveryTrialsValidation(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	done := putResult(t, e, rel, domain.StateCompleted, "full", 3)
	long := putResult(t, e, rel, domain.StateCompleted, "full", 12)
	running := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateRehearsing, Mode: "full"})
	cases := []struct {
		name   string
		parent string
		cand   string
		ks     []int
		code   domain.Code
	}{
		{"unknown parent", "cmp_missing", "c1", nil, domain.CodeNotFound},
		{"unfinished parent", running.ID, "c1", nil, domain.CodeConflict},
		{"unknown candidate", done.ID, "c9", nil, domain.CodeNotFound},
		{"checkpoint 0", done.ID, "c1", []int{0}, domain.CodeInvalidInput},
		{"checkpoint past the end", done.ID, "c1", []int{4}, domain.CodeInvalidInput},
		{"too many checkpoints", long.ID, "c1", []int{1, 2, 3, 4, 5, 6, 7, 8, 9}, domain.CodeInvalidInput},
	}
	for _, tc := range cases {
		if _, err := e.StartRecoveryTrials(ctx, testProject, tc.parent, tc.cand, tc.ks, "", "dev"); domain.CodeOf(err) != tc.code {
			t.Errorf("%s: got %v, want %s", tc.name, err, tc.code)
		}
	}
	c, err := e.StartRecoveryTrials(ctx, testProject, done.ID, "c1", []int{3, 1, 3}, "", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode != "full" || c.Trial == nil || c.Trial.Parent != done.ID || c.Trial.Candidate != "c1" || len(c.Trial.Checkpoints) != 2 || c.Release != rel.ID {
		t.Fatalf("trial campaign: %+v", c)
	}
	again, err := e.StartRecoveryTrials(ctx, testProject, done.ID, "c1", []int{1, 3}, "key-1", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if same, err := e.StartRecoveryTrials(ctx, testProject, done.ID, "c1", []int{1, 3}, "key-1", "dev"); err != nil || same.ID != again.ID {
		t.Fatalf("idempotency key must return the same trial campaign: %v", err)
	}
}
