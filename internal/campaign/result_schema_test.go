package campaign

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-29, SD-04: a stored result validates against schemas/result/campaign-result.v1 even when a
// supplied candidate has no actions and a checkpoint has no trials; those fields are arrays, never
// null, as the SDK types declare.
func TestResultArraysNeverNull(t *testing.T) {
	res := &Result{ResultVersion: ResultVersion, CampaignID: "cmp_1", Project: "p", Release: "rel_1",
		State: domain.StateCompleted, Verdict: domain.VerdictNoTestedPlan,
		Candidates: []CandidateResult{{ID: "supplied-1", Origin: "supplied", ModelVerdict: "MODEL_UNSAFE", LabVerdict: "NOT_RUN",
			Recovery: []rehearsal.Recovery{{AfterSteps: 1, Verdict: domain.RecoveryUnknown}}}},
		Coverage: Coverage{Model: "bounded", Statement: "s"}}
	if err := releases.ValidateJSON("result/campaign-result.v1.schema.json", res); err == nil {
		t.Fatal("null arrays must not validate")
	}
	normalizeResultArrays(res)
	if err := releases.ValidateJSON("result/campaign-result.v1.schema.json", res); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	for _, null := range []string{`"actions":null`, `"trials":null`, `"gaps":null`, `"digests":null`} {
		if strings.Contains(string(b), null) {
			t.Errorf("%s in %s", null, b)
		}
	}
}
