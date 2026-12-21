package rehearsal

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

func eventInventory() *inventory.Inventory {
	return &inventory.Inventory{Usage: []inventory.VersionUsage{
		{Service: "orders", Version: "old", Channels: []inventory.ChannelUse{{Channel: "orders.created", Kind: "queue", Writes: "OrderCreated.v1"}}},
		{Service: "orders", Version: "new", Channels: []inventory.ChannelUse{{Channel: "orders.created", Kind: "queue", Writes: "OrderCreated.v2"}}},
		{Service: "billing", Version: "old", Channels: []inventory.ChannelUse{{Channel: "orders.created", Kind: "queue", Reads: []string{"OrderCreated.v1"}, DuplicatesAllowed: true}}},
		{Service: "billing", Version: "new", Channels: []inventory.ChannelUse{{Channel: "orders.created", Kind: "queue", Reads: []string{"OrderCreated.v1", "OrderCreated.v2"}, DuplicatesAllowed: true}}},
	}}
}

func publishReqs(classes ...string) []workload.Request {
	var out []workload.Request
	for i, c := range classes {
		out = append(out, workload.Request{Seq: i, Kind: "publish", Channel: "orders.created", EventClass: c})
	}
	return out
}

// RL-FR-16, RL-T-15: events are published only while a producer of their class is active; new
// producers' events reach old consumers in the mixed phase; when the last producer of a class
// retires, one window still delivers that class as pending old events; duplicates are injected only
// on channels whose contracts allow them.
func TestShapeEvents(t *testing.T) {
	m := newEventModel(eventInventory())
	classes := []string{"OrderCreated.v1", "OrderCreated.v2", "Audit.v1"}
	// Baseline: only the old producer runs. v2 is skipped; Audit.v1 has no in-scope writer.
	reqs := publishReqs("OrderCreated.v1", "OrderCreated.v2", "Audit.v1", "OrderCreated.v1")
	prod, pending := m.shapeEvents(reqs, classes, map[string][]string{"orders": {"old"}, "billing": {"old"}}, nil)
	if reqs[0].Kind != "publish" || reqs[1].Kind != "skip" || !strings.Contains(reqs[1].SkipReason, "OrderCreated.v2") || reqs[2].Kind != "publish" {
		t.Fatalf("baseline gating %+v", reqs)
	}
	if len(pending) != 0 || !prod["OrderCreated.v1"] || prod["OrderCreated.v2"] || !prod["Audit.v1"] {
		t.Fatalf("baseline produced %v pending %v", prod, pending)
	}
	if reqs[0].Duplicate || !reqs[3].Duplicate {
		t.Fatalf("every second event on a duplicates-allowed channel is delivered twice: %+v", reqs)
	}
	// Mixed: both producers active, so new events meet old consumers.
	reqs = publishReqs("OrderCreated.v2", "OrderCreated.v1")
	prod, pending = m.shapeEvents(reqs, classes, map[string][]string{"orders": {"new", "old"}, "billing": {"old"}}, prod)
	if reqs[0].Kind != "publish" || reqs[1].Kind != "publish" || len(pending) != 0 {
		t.Fatalf("mixed gating %+v pending %v", reqs, pending)
	}
	// Old producer retired: v1 events are delivered once more as pending old events.
	reqs = publishReqs("OrderCreated.v1", "OrderCreated.v2")
	prod, pending = m.shapeEvents(reqs, classes, map[string][]string{"orders": {"new"}, "billing": {"old"}}, prod)
	if reqs[0].Kind != "publish" || !reqs[0].Pending || reqs[1].Pending || len(pending) != 1 || pending[0] != "OrderCreated.v1" {
		t.Fatalf("retired producer %+v pending %v", reqs, pending)
	}
	// Next window: no more v1 events.
	reqs = publishReqs("OrderCreated.v1")
	_, pending = m.shapeEvents(reqs, classes, map[string][]string{"orders": {"new"}, "billing": {"new"}}, prod)
	if reqs[0].Kind != "skip" || len(pending) != 0 {
		t.Fatalf("pending batch is delivered once: %+v %v", reqs, pending)
	}
	// No duplicates on a channel whose contracts do not allow them.
	m2 := newEventModel(&inventory.Inventory{})
	reqs = publishReqs("x", "x")
	m2.shapeEvents(reqs, []string{"x"}, nil, nil)
	if reqs[1].Duplicate {
		t.Fatalf("duplicate injected on a channel that does not allow it")
	}
}

// faultRuntime records network faults.
type faultRuntime struct {
	lab.Runtime
	mu      sync.Mutex
	calls   []string
	failFor string
}

func (f *faultRuntime) rec(op string, in *lab.Instance) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op+" "+in.Name)
	if op == f.failFor {
		return errors.New(op + " refused")
	}
	return nil
}
func (f *faultRuntime) Partition(_ context.Context, _ *lab.Lab, in *lab.Instance) error {
	return f.rec("partition", in)
}
func (f *faultRuntime) Heal(_ context.Context, _ *lab.Lab, in *lab.Instance) error {
	return f.rec("heal", in)
}
func (f *faultRuntime) Freeze(_ context.Context, _ *lab.Lab, in *lab.Instance) error {
	return f.rec("freeze", in)
}
func (f *faultRuntime) Thaw(_ context.Context, _ *lab.Lab, in *lab.Instance) error {
	return f.rec("thaw", in)
}

func faultSession(rt lab.Runtime, faults ...releases.FaultSpec) *session {
	l := &lab.Lab{Instances: map[string]*lab.Instance{
		"rl-x-api-old-0": {Name: "rl-x-api-old-0", Role: "service", Service: "api", Version: "old", Alias: "api-old-0"},
		"rl-x-redis":     {Name: "rl-x-redis", Role: "cache", Alias: "redis"},
	}}
	e := &Env{Runtime: rt, Workload: &releases.Workload{Faults: faults}}
	return &session{env: e, l: l, trace: &Trace{}}
}

// RL-FR-19: a stall freezes and a timeout partitions the target for durationMs during the step's
// window, both are restored before the checkpoint; a target that cannot be restored is an
// infrastructure error; a fault that cannot be injected or targets nothing is UNSUPPORTED; declared
// faults a complete run never injected are reported (never silently skipped).
func TestNetworkFaults(t *testing.T) {
	rt := &faultRuntime{}
	s := faultSession(rt,
		releases.FaultSpec{ID: "slow-cache", Kind: "stall", Target: "redis", AtStep: 1, DurationMs: 30},
		releases.FaultSpec{ID: "cut-api", Kind: "timeout", Target: "api", AtStep: 1, DurationMs: 10},
		releases.FaultSpec{ID: "later", Kind: "timeout", Target: "api", AtStep: 5},
		releases.FaultSpec{ID: "ghost", Kind: "stall", Target: "nope", AtStep: 2},
		releases.FaultSpec{ID: "worker", Kind: "workerInterrupt", Target: "api"},
	)
	start := time.Now()
	heal := s.netFaults(context.Background(), 1)
	if err := heal(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 30*time.Millisecond {
		t.Fatalf("heal returned before the fault duration")
	}
	got := strings.Join(rt.calls, ",")
	for _, want := range []string{"freeze rl-x-redis", "thaw rl-x-redis", "partition rl-x-api-old-0", "heal rl-x-api-old-0"} {
		if !strings.Contains(got, want) {
			t.Fatalf("calls %s: missing %s", got, want)
		}
	}
	_ = s.netFaults(context.Background(), 2)()
	if len(s.trace.Unsupported) != 1 || !strings.Contains(s.trace.Unsupported[0], "ghost") {
		t.Fatalf("unknown target must be UNSUPPORTED: %v", s.trace.Unsupported)
	}
	un := strings.Join(s.uninjectedFaults(), "\n")
	if !strings.Contains(un, "later") || !strings.Contains(un, "ghost") || !strings.Contains(un, "workerInterrupt") || strings.Contains(un, "slow-cache") || strings.Contains(un, "cut-api") {
		t.Fatalf("uninjected faults: %s", un)
	}

	// Restore failure is an error; an injection failure is UNSUPPORTED.
	rt2 := &faultRuntime{failFor: "heal"}
	s2 := faultSession(rt2, releases.FaultSpec{ID: "cut", Kind: "timeout", Target: "api", AtStep: 1, DurationMs: 1})
	if err := s2.netFaults(context.Background(), 1)(); err == nil {
		t.Fatalf("a target that cannot be healed must be reported")
	}
	rt3 := &faultRuntime{failFor: "freeze"}
	s3 := faultSession(rt3, releases.FaultSpec{ID: "slow", Kind: "stall", Target: "redis", AtStep: 1, DurationMs: 1})
	if err := s3.netFaults(context.Background(), 1)(); err != nil || len(s3.trace.Unsupported) != 1 {
		t.Fatalf("injection failure must be UNSUPPORTED: %v %v", err, s3.trace.Unsupported)
	}
	// Schema fault kinds map onto the lab's fault implementations.
	for k, want := range map[string]string{"crash": "crash", "kill-replica": "crash", "partialBackfill": "partialBackfill", "backfill-interrupt": "partialBackfill", "delay": "delay", "stall": "stall"} {
		if faultKind(k) != want {
			t.Fatalf("faultKind(%s) = %s", k, faultKind(k))
		}
	}
}

// RL-FR-16, RL-FR-17: without a broker or cache in the lab, drain/invalidate actions and publish
// outcomes are recorded as UNSUPPORTED and the run is never PASS.
func TestChannelActionsWithoutRuntimeAreUnsupported(t *testing.T) {
	s := faultSession(&faultRuntime{})
	ctx := context.Background()
	if err := s.drain(ctx, 1, "orders.created"); err != nil {
		t.Fatal(err)
	}
	if err := s.invalidate(ctx, 2, "catalog"); err != nil {
		t.Fatal(err)
	}
	o := workload.Outcome{Class: workload.Unsupported, Detail: "publish to orders.created: the lab has no event broker"}
	o.Action, o.Kind = "created", "publish"
	s.unsupportedOutcomes(1, []workload.Outcome{o, o})
	if len(s.trace.Unsupported) != 3 {
		t.Fatalf("unsupported %v", s.trace.Unsupported)
	}
	s.trace.Checkpoints = []Checkpoint{{Results: []oracle.Result{{Invariant: "e", Status: oracle.Pass}}}}
	if st := s.trace.Status(); st != oracle.Inconclusive {
		t.Fatalf("status %s", st)
	}
	if s.settle(ctx, 1, nil) != nil {
		t.Fatalf("no broker means no pending observation")
	}
}

// RL-FR-16: the compose-pg-rabbitmq profile promises a broker; a topology without a RabbitMQ broker
// yields an UNKNOWN lab note (blocks TESTED_PASS), never a silent pass of the event path.
func TestRabbitMQProfileWithoutBrokerIsUnknown(t *testing.T) {
	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	inv, err := inventory.Build(reg, spec, inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		imgs[im.Image] = im.Image + "@sha256:" + strings.Repeat("a", 64)
	}
	note := func(runtime string) []string {
		spec.Runtime = runtime
		_, _, notes, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Images: imgs, LeaseSeconds: 600})
		if err != nil {
			t.Fatal(err)
		}
		return lab.Unmodeled(notes)
	}
	if un := note("compose-pg-rabbitmq"); len(un) != 1 || !strings.Contains(un[0], "no RabbitMQ broker") {
		t.Fatalf("notes %v", un)
	}
	if un := note("compose-pg"); len(un) != 0 {
		t.Fatalf("compose-pg needs no broker: %v", un)
	}
}
