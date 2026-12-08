package campaign

import (
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
)

// passingRun is a decide() fixture whose only model candidate passed the lab with a detected negative
// control and a tested rollback: without unmodelled components it is a TESTED_PASS.
func passingRun(t *testing.T) *run {
	t.Helper()
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	r.res.NegativeControl = "DETECTED:cx1"
	r.res.Candidates = []CandidateResult{{ID: "c1", Origin: "model", LabVerdict: "LAB_PASS", ModelVerdict: "MODEL_PASS", Coverage: "MODEL_CHECKED",
		Recovery: []rehearsal.Recovery{{AfterSteps: 1, Verdict: domain.RecoveryRollbackTested}}}}
	r.plan.Candidates = []compiler.PlannedCandidate{{ID: "c1", Coverage: "MODEL_CHECKED"}}
	return r
}

func unknownGaps(c Coverage) []compiler.CoverageGap {
	var out []compiler.CoverageGap
	for _, g := range c.Gaps {
		if strings.HasPrefix(g.Detail, lab.UnknownNotePrefix) {
			out = append(out, g)
		}
	}
	return out
}

func assertBlocked(t *testing.T, r *run, want string) {
	t.Helper()
	if r.res.Verdict == domain.VerdictTestedPass || r.res.Verdict != domain.VerdictInconclusive {
		t.Fatalf("verdict %s, want INCONCLUSIVE", r.res.Verdict)
	}
	if r.res.Gate.Passed || r.res.Gate.ExitCode == policy.ExitOK || r.res.SelectedCandidate != nil {
		t.Fatalf("gate passed with unmodelled components: %+v sel=%v", r.res.Gate, r.res.SelectedCandidate)
	}
	cr := r.res.Candidates[0]
	if cr.LabVerdict != string(domain.VerdictInconclusive) {
		t.Fatalf("candidate verdict %s", cr.LabVerdict)
	}
	if !strings.Contains(strings.Join(cr.Notes, "\n"), want) {
		t.Fatalf("candidate notes do not name %q: %v", want, cr.Notes)
	}
	gaps := unknownGaps(r.res.Coverage)
	found := false
	for _, g := range gaps {
		if strings.Contains(g.Subject+" "+g.Detail, want) {
			found = true
		}
	}
	if !found {
		t.Fatalf("%q not listed as UNKNOWN coverage: %+v", want, r.res.Coverage.Gaps)
	}
	for _, u := range r.res.Coverage.Untested {
		if strings.HasPrefix(u, lab.UnknownNotePrefix) {
			t.Fatalf("UNKNOWN component reported as a plain untested note: %q", u)
		}
	}
}

// Control: the fixture really is a TESTED_PASS without unmodelled components, so the tests below
// prove the downgrade comes from the unmodelled components.
func TestPassingRunFixturePasses(t *testing.T) {
	r := passingRun(t)
	r.decide(true, false)
	if r.res.Verdict != domain.VerdictTestedPass || !r.res.Gate.Passed {
		t.Fatalf("fixture verdict %s gate %+v notes %v", r.res.Verdict, r.res.Gate, r.res.Candidates[0].Notes)
	}
}

// RL-FR-10, RL-FR-26, RL-T-09: an out-of-scope k8s Job (any lab.Unmodeled note) was never rehearsed:
// an otherwise passing lab run is INCONCLUSIVE, the gate blocks and the job is UNKNOWN coverage.
func TestUnmodeledComponentBlocksTestedPass(t *testing.T) {
	r := passingRun(t)
	r.notes = []string{
		"orders@fixed: env DB_PASSWORD dropped (external endpoint or credential)",
		lab.UnknownNotePrefix + "out-of-scope job backfill is not modeled in the lab (role \"job\" not supported)",
	}
	r.decide(true, false)
	assertBlocked(t, r, "backfill")
}

// RL-FR-10, RL-T-09: an inventory unknown with no model subject (compiler.Build ModelGaps) keeps the
// verdict away from TESTED_PASS and is listed as UNKNOWN coverage.
func TestModelGapBlocksTestedPass(t *testing.T) {
	r := passingRun(t)
	r.gaps = []compiler.ModelGap{{Subject: "service:audit-log", Reason: "service is not modeled"}}
	r.decide(true, false)
	assertBlocked(t, r, "service:audit-log")
}
