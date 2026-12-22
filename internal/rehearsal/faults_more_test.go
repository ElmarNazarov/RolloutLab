package rehearsal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// noStartRuntime is a kill runtime that cannot start replicas any more.
type noStartRuntime struct{ *killRuntime }

func (noStartRuntime) StartReplica(context.Context, *lab.Lab, string, int) (*lab.Instance, error) {
	return nil, errors.New("no capacity")
}

// RL-FR-19: only delay, stall and timeout are timed faults; a timed fault without durationMs lasts the
// default duration and is healed when the run is cancelled.
func TestTimedFaultDefaults(t *testing.T) {
	s := faultSession(&faultRuntime{})
	if _, why := s.netFaultOf(releases.FaultSpec{ID: "c", Kind: "crash"}); why != "not a timed fault" {
		t.Fatalf("crash as timed fault: %q", why)
	}
	rt := &faultRuntime{}
	s = faultSession(rt, releases.FaultSpec{ID: "cut", Kind: "timeout", Target: "api", AtStep: 1})
	ctx, cancel := context.WithCancel(context.Background())
	heal := s.netFaults(ctx, 1)
	inj := eventsOf(s.trace, "fault.injected")
	if len(inj) != 1 || !strings.HasSuffix(inj[0].Detail, "for 3s") {
		t.Fatalf("default duration: %+v", inj)
	}
	cancel()
	if err := heal(); err != nil || len(eventsOf(s.trace, "fault.healed")) != 1 || strings.Join(rt.calls, ",") != "partition rl-x-api-old-0,heal rl-x-api-old-0" {
		t.Fatalf("heal after cancel: %v calls %v", err, rt.calls)
	}
}

// RL-FR-20: an interruption is verifiable when any approved invariant checks acknowledged writes,
// wherever it is listed.
func TestHasAckCheckAnyInvariant(t *testing.T) {
	plain := releases.Invariant{ID: "errors", Expect: map[string]map[string]any{"serverErrors": {"max": 0}}}
	acked := releases.Invariant{ID: "acked", Expect: map[string]map[string]any{"ackedPresent": {"table": "orders"}}}
	s := &session{env: &Env{Invariants: []releases.Invariant{plain, acked}}}
	if !s.hasAckCheck() {
		t.Fatal("ackedPresent after another invariant not found")
	}
	s.env.Invariants = []releases.Invariant{plain}
	if s.hasAckCheck() {
		t.Fatal("no ackedPresent invariant")
	}
}

// RL-FR-19, RL-FR-20: a target whose replicas are gone when the kill fires is UNSUPPORTED (nothing
// injected); a replica that cannot be restarted after the window is an error of the fault, and the
// first error of an interruption is the one reported.
func TestWorkerInterruptKillAndRestartFailures(t *testing.T) {
	ctx := context.Background()
	f := releases.FaultSpec{ID: "kill-api", Kind: "workerInterrupt", Target: "api", AtStep: 1}
	s, kr := interruptSession(t, 1, false, f)
	wi := s.workerInterrupts(1)
	for _, in := range s.l.Replicas("api", "") {
		delete(s.l.Instances, in.Name)
	}
	wi.hook()(ctx)
	if len(kr.kills) != 0 || s.injected["kill-api"] || !strings.Contains(strings.Join(s.trace.Unsupported, ""), "no running replica of api at the kill") {
		t.Fatalf("kill without replicas: kills %v unsupported %v", kr.kills, s.trace.Unsupported)
	}

	s, _ = interruptSession(t, 2, false, f)
	wi = s.workerInterrupts(1)
	wi.hook()(ctx)
	s.env.Runtime = noStartRuntime{s.env.Runtime.(*killRuntime)}
	err := wi.finish(ctx)
	if err == nil || !strings.Contains(err.Error(), "fault kill-api: restarting") || !strings.Contains(err.Error(), "no capacity") {
		t.Fatalf("restart after the window: %v", err)
	}
	if len(eventsOf(s.trace, "fault.recovered")) != 0 {
		t.Fatal("a failed restart is not a recovery")
	}
	wi.fail(errors.New("second error"))
	if !strings.Contains(wi.err.Error(), "fault kill-api: restarting") {
		t.Fatalf("first error replaced: %v", wi.err)
	}
	s.faultError(1, err)
	if s.trace.InfraError == "" || s.trace.Failure != "" {
		t.Fatalf("restart error is infrastructure: %q %q", s.trace.InfraError, s.trace.Failure)
	}
}
