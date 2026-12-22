package rehearsal

import (
	"context"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
)

// lostRuntime reports lab members lost to the infrastructure, like the kube lab after a node loss.
type lostRuntime struct {
	*faultRuntime
	lost     error
	thorough []bool
	downs    int
}

func (r *lostRuntime) LabLost(_ context.Context, _ *lab.Lab, thorough bool) error {
	r.thorough = append(r.thorough, thorough)
	return r.lost
}

func (r *lostRuntime) Down(context.Context, *lab.Lab) error { r.downs++; return nil }

// RL-T-29, RL-NFR-10: a failure observed while the lab lost pods (a lost lab node) is recorded as an
// infrastructure error, never as a finding about the release or a pass, also through runtime
// wrappers; the lab is still torn down. A lab that lost nothing keeps its failure.
func TestSessionCloseRecordsLostLab(t *testing.T) {
	rt := &lostRuntime{faultRuntime: &faultRuntime{}, lost: domain.E(domain.CodeInconclusive, "lab pods lost: api-old-0 (pod gone)")}
	s := faultSession(unwrapRuntime{rt})
	s.trace.Failure = "step 1 deploy: connection timed out"
	s.close(context.Background())
	if !strings.Contains(s.trace.InfraError, "lab infrastructure lost") || !strings.Contains(s.trace.InfraError, "api-old-0") {
		t.Fatalf("infra error %q", s.trace.InfraError)
	}
	if s.trace.Status() == "PASS" || len(rt.thorough) != 1 || !rt.thorough[0] || rt.downs != 1 {
		t.Fatalf("status %s thorough %v downs %d", s.trace.Status(), rt.thorough, rt.downs)
	}
	if len(eventsOf(s.trace, "lab.lost")) != 1 {
		t.Fatalf("no lab.lost event: %+v", s.trace.Events)
	}

	ok := &lostRuntime{faultRuntime: &faultRuntime{}}
	s2 := faultSession(ok)
	s2.trace.Failure = "step 1 deploy: invariant broken"
	s2.close(context.Background())
	if s2.trace.InfraError != "" || s2.trace.Failure == "" || ok.downs != 1 {
		t.Fatalf("a lab that lost nothing must keep its failure: %+v", s2.trace)
	}

	// An infrastructure error already recorded keeps its text and names the lost members too.
	s3 := faultSession(rt)
	s3.trace.InfraError = "step 2: exec failed"
	s3.close(context.Background())
	if !strings.HasPrefix(s3.trace.InfraError, "step 2: exec failed; lab infrastructure lost: ") {
		t.Fatalf("infra error %q", s3.trace.InfraError)
	}
}
