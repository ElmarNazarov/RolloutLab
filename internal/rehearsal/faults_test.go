package rehearsal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// SetLatency records latency changes on proxied instances; an instance without a proxy is handed to
// the embedded runtime (the Docker runtime's own check) when there is one.
func (f *faultRuntime) SetLatency(ctx context.Context, l *lab.Lab, in *lab.Instance, ms, jitter int) error {
	if in.Proxy == nil && f.Runtime != nil {
		return f.Runtime.SetLatency(ctx, l, in, ms, jitter)
	}
	op := "latency"
	if ms == 0 && jitter == 0 {
		op = "unlatency"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("%s %s %d/%d", op, in.Name, ms, jitter))
	if op == f.failFor {
		return errors.New(op + " refused")
	}
	return nil
}

func proxiedSession(rt lab.Runtime, faults ...releases.FaultSpec) *session {
	s := faultSession(rt, faults...)
	api := s.l.Instances["rl-x-api-old-0"]
	api.Host, api.Port = "rl-x-api-old-0", 8000
	api.Proxy = &lab.Instance{Name: "rl-x-api-old-0-lp", Role: lab.RoleProxy, Host: "rl-x-api-old-0-lp", Port: 8000}
	return s
}

func eventsOf(tr *Trace, kind string) []Event {
	var out []Event
	for _, e := range tr.Events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// RL-FR-19: a delay sets the declared latency and jitter on the target's delay proxy for durationMs
// during the step's window and removes it before the checkpoint (trace mode proxy-latency); a stall
// freezes the target (mode pause); a latency that cannot be removed is an infrastructure error.
func TestDelayFaultProxyLatency(t *testing.T) {
	rt := &faultRuntime{}
	s := proxiedSession(rt,
		releases.FaultSpec{ID: "slow-api", Kind: "delay", Target: "api", AtStep: 1, DurationMs: 30, LatencyMs: 200, JitterMs: 20},
		releases.FaultSpec{ID: "stall-cache", Kind: "stall", Target: "redis", AtStep: 1, DurationMs: 10},
	)
	start := time.Now()
	if err := s.netFaults(context.Background(), 1)(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 30*time.Millisecond {
		t.Fatal("latency removed before the fault duration")
	}
	got := strings.Join(rt.calls, ",")
	for _, want := range []string{"latency rl-x-api-old-0 200/20", "unlatency rl-x-api-old-0 0/0", "freeze rl-x-redis", "thaw rl-x-redis"} {
		if !strings.Contains(got, want) {
			t.Fatalf("calls %s: missing %s", got, want)
		}
	}
	if strings.Contains(got, "freeze rl-x-api") {
		t.Fatalf("a delay must not pause the target: %s", got)
	}
	inj := eventsOf(s.trace, "fault.injected")
	if len(inj) != 2 || len(eventsOf(s.trace, "fault.healed")) != 2 {
		t.Fatalf("events %+v", s.trace.Events)
	}
	var modes []string
	for _, e := range inj {
		modes = append(modes, e.Action+": "+e.Detail)
	}
	m := strings.Join(modes, "\n")
	if !strings.Contains(m, "delay: mode proxy-latency: added 200 ms latency (jitter 20 ms) per direction to rl-x-api-old-0") || !strings.Contains(m, "stall: mode pause: froze rl-x-redis") {
		t.Fatalf("trace modes:\n%s", m)
	}
	if len(s.trace.Unsupported) != 0 || len(s.uninjectedFaults()) != 0 {
		t.Fatalf("unsupported %v uninjected %v", s.trace.Unsupported, s.uninjectedFaults())
	}
	// The workload driver reaches a proxied replica through its proxy, so it sees the latency too.
	if ts := s.targets("api", ""); len(ts) != 1 || ts[0].BaseURL != "http://rl-x-api-old-0-lp:8000" {
		t.Fatalf("targets %+v", ts)
	}

	rt2 := &faultRuntime{failFor: "unlatency"}
	s2 := proxiedSession(rt2, releases.FaultSpec{ID: "slow", Kind: "delay", Target: "api", AtStep: 1, DurationMs: 1, LatencyMs: 50})
	if err := s2.netFaults(context.Background(), 1)(); err == nil || !strings.Contains(err.Error(), "restoring rl-x-api-old-0") {
		t.Fatalf("a latency that cannot be removed must be reported: %v", err)
	}
}

// RL-FR-19: a delay on a target without a delay proxy, or without latencyMs, is UNSUPPORTED with the
// reason and never reported as injected; the target is never paused instead.
func TestDelayFaultWithoutProxyUnsupported(t *testing.T) {
	rt := &faultRuntime{Runtime: &lab.DockerRuntime{}}
	s := proxiedSession(rt,
		releases.FaultSpec{ID: "slow-cache", Kind: "delay", Target: "redis", AtStep: 1, DurationMs: 5, LatencyMs: 100},
		releases.FaultSpec{ID: "no-latency", Kind: "delay", Target: "api", AtStep: 1, DurationMs: 5},
	)
	s.l.ProxyUnavailable = "lab proxy binary rolloutlab-labproxy not found"
	if err := s.netFaults(context.Background(), 1)(); err != nil {
		t.Fatal(err)
	}
	if len(rt.calls) != 0 || len(eventsOf(s.trace, "fault.injected")) != 0 {
		t.Fatalf("nothing may be injected: calls %v events %+v", rt.calls, s.trace.Events)
	}
	un := strings.Join(s.trace.Unsupported, "\n")
	if len(s.trace.Unsupported) != 2 || !strings.Contains(un, "slow-cache") || !strings.Contains(un, "rolloutlab-labproxy not found") ||
		!strings.Contains(un, "no-latency") || !strings.Contains(un, "latencyMs") {
		t.Fatalf("unsupported:\n%s", un)
	}
	if len(s.uninjectedFaults()) != 2 {
		t.Fatalf("uninjected %v", s.uninjectedFaults())
	}
	if err := (&lab.DockerRuntime{}).SetLatency(context.Background(), s.l, s.l.Instances["rl-x-redis"], 1, 0); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("latency without proxy: %v", err)
	}
}

// RL-FR-19, RL-FR-11: the containers a delay fault targets (every version of a targeted service, or
// the named infrastructure container) are declared with a delay proxy; other containers, stall and
// timeout targets are not; a target without a declared port is noted and left unproxied. NewEnv does
// this for the release's workload.
func TestFrontDelayTargets(t *testing.T) {
	m := lab.Manifest{APIVersion: lab.ManifestVersion, LabID: "x", Project: "p", LeaseSeconds: 60}
	m.Network.Internal = true
	digest := "sha256:" + strings.Repeat("a", 64)
	m.Containers = []lab.ContainerDecl{
		{Name: "postgres", Image: digest, Role: "database", Port: 5432},
		{Name: "redis", Image: digest, Role: "cache", Port: 6379},
		{Name: "api-old", Image: digest, Role: "service", Service: "api", Version: "old", Port: 8000},
		{Name: "api-new", Image: digest, Role: "service", Service: "api", Version: "new", Port: 8000},
		{Name: "billing-old", Image: digest, Role: "service", Service: "billing", Version: "old", Port: 8000},
		{Name: "consumer-old", Image: digest, Role: "worker", Service: "consumer", Version: "old"},
	}
	notes := frontProxyTargets(&m, []releases.FaultSpec{
		{ID: "d1", Kind: "delay", Target: "api", LatencyMs: 10},
		{ID: "d2", Kind: "delay", Target: "postgres", LatencyMs: 10},
		{ID: "d3", Kind: "delay", Target: "consumer", LatencyMs: 10},
		{ID: "s1", Kind: "stall", Target: "redis"},
		{ID: "t1", Kind: "timeout", Target: "billing"},
	}, false)
	want := map[string]bool{"postgres": true, "api-old": true, "api-new": true}
	for _, c := range m.Containers {
		if c.LatencyProxy != want[c.Name] {
			t.Fatalf("%s: latencyProxy %v", c.Name, c.LatencyProxy)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "consumer-old declares no port") {
		t.Fatalf("notes %v", notes)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}

	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	w := reg.Workloads[spec.WorkloadRef]
	w.Faults = []releases.FaultSpec{{ID: "slow-api", Kind: "delay", Target: "api", AtStep: 2, LatencyMs: 150}}
	reg.Workloads[spec.WorkloadRef] = w
	inv, err := inventory.Build(reg, spec, inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		imgs[im.Image] = im.Image + "@sha256:" + strings.Repeat("a", 64)
	}
	env, _, _, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Images: imgs, LeaseSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range env.Manifest.Containers {
		if c.LatencyProxy != (c.Service == "api") {
			t.Fatalf("warehouse %s: latencyProxy %v", c.Name, c.LatencyProxy)
		}
	}
}

// RL-FR-19, RL-FR-35: on a runtime that stalls targets in their delay proxy (the kube lab), stall
// targets are declared with a delay proxy too (a port-less one is noted and left unproxied, so its
// stall is UNSUPPORTED at run time); timeout targets never are. NewEnv asks the runtime, also behind
// a wrapping runtime.
func TestFrontStallTargetsOnProxyStallRuntime(t *testing.T) {
	m := lab.Manifest{APIVersion: lab.ManifestVersion, LabID: "x", Project: "p", LeaseSeconds: 60}
	m.Network.Internal = true
	digest := "sha256:" + strings.Repeat("a", 64)
	m.Containers = []lab.ContainerDecl{
		{Name: "redis", Image: digest, Role: "cache", Port: 6379},
		{Name: "api-old", Image: digest, Role: "service", Service: "api", Version: "old", Port: 8000},
		{Name: "billing-old", Image: digest, Role: "service", Service: "billing", Version: "old", Port: 8000},
		{Name: "consumer-old", Image: digest, Role: "worker", Service: "consumer", Version: "old"},
	}
	faults := []releases.FaultSpec{
		{ID: "s1", Kind: "stall", Target: "redis"},
		{ID: "s2", Kind: "stall", Target: "consumer"},
		{ID: "t1", Kind: "timeout", Target: "billing"},
	}
	plain := m
	plain.Containers = append([]lab.ContainerDecl(nil), m.Containers...)
	if notes := frontProxyTargets(&plain, faults, false); len(notes) != 0 {
		t.Fatalf("pausing runtime: notes %v", notes)
	}
	for _, c := range plain.Containers {
		if c.LatencyProxy {
			t.Fatalf("a pausing runtime needs no proxy for %s", c.Name)
		}
	}
	notes := frontProxyTargets(&m, faults, true)
	want := map[string]bool{"redis": true}
	for _, c := range m.Containers {
		if c.LatencyProxy != want[c.Name] {
			t.Fatalf("%s: latencyProxy %v", c.Name, c.LatencyProxy)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "stall fault s2") || !strings.Contains(notes[0], "consumer-old declares no port") {
		t.Fatalf("notes %v", notes)
	}

	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	w := reg.Workloads[spec.WorkloadRef]
	w.Faults = []releases.FaultSpec{{ID: "stall-api", Kind: "stall", Target: "api", AtStep: 2, DurationMs: 1500}}
	reg.Workloads[spec.WorkloadRef] = w
	inv, err := inventory.Build(reg, spec, inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		imgs[im.Image] = im.Image + "@sha256:" + strings.Repeat("a", 64)
	}
	for rt, proxied := range map[lab.Runtime]bool{&lab.KubeRuntime{}: true, unwrapRuntime{&lab.KubeRuntime{}}: true, &lab.DockerRuntime{}: false} {
		env, _, _, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: rt, Images: imgs, LeaseSeconds: 600})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range env.Manifest.Containers {
			if c.LatencyProxy != (proxied && c.Service == "api") {
				t.Fatalf("%s warehouse %s: latencyProxy %v", rt.Name(), c.Name, c.LatencyProxy)
			}
		}
	}
}

// unwrapRuntime wraps a runtime the way the campaign's note collector does.
type unwrapRuntime struct{ lab.Runtime }

func (u unwrapRuntime) Unwrap() lab.Runtime { return u.Runtime }

// proxyStallRuntime is a fault runtime that stalls in the delay proxy, like the kube lab.
type proxyStallRuntime struct{ *faultRuntime }

func (proxyStallRuntime) StallsThroughProxy() bool { return true }

// RL-FR-19, RL-FR-35: on a runtime that stalls in the delay proxy the stall is recorded as mode
// proxy-stall (traffic held in the proxy), not as a pause; a refused stall is UNSUPPORTED.
func TestStallFaultThroughProxyMode(t *testing.T) {
	frt := &faultRuntime{}
	s := proxiedSession(proxyStallRuntime{frt}, releases.FaultSpec{ID: "stall-api", Kind: "stall", Target: "api", AtStep: 1, DurationMs: 20})
	if err := s.netFaults(context.Background(), 1)(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(frt.calls, ","); got != "freeze rl-x-api-old-0,thaw rl-x-api-old-0" {
		t.Fatalf("calls %s", got)
	}
	inj := eventsOf(s.trace, "fault.injected")
	if len(inj) != 1 || !strings.Contains(inj[0].Detail, "mode proxy-stall: held all traffic forwarded through the delay proxy to rl-x-api-old-0") {
		t.Fatalf("events %+v", s.trace.Events)
	}
	if strings.Contains(inj[0].Detail, "pause") {
		t.Fatalf("a proxy stall must not be reported as a pause: %s", inj[0].Detail)
	}
	frt2 := &faultRuntime{failFor: "freeze"}
	s2 := proxiedSession(proxyStallRuntime{frt2}, releases.FaultSpec{ID: "stall-api", Kind: "stall", Target: "api", AtStep: 1, DurationMs: 1})
	if err := s2.netFaults(context.Background(), 1)(); err != nil || len(s2.trace.Unsupported) != 1 || len(s2.uninjectedFaults()) != 1 {
		t.Fatalf("refused stall: %v %v %v", err, s2.trace.Unsupported, s2.uninjectedFaults())
	}
}

// killRuntime kills and restarts replicas of the local test server runtime.
type killRuntime struct {
	*fakeRuntime
	kills   []string
	killErr error
}

func (k *killRuntime) Kill(_ context.Context, l *lab.Lab, in *lab.Instance) error {
	if k.killErr != nil {
		return k.killErr
	}
	k.kills = append(k.kills, in.Name)
	delete(l.Instances, in.Name)
	return nil
}

// interruptSession runs n replicas of api answering on a local server, with an ackedPresent
// invariant unless noAck.
func interruptSession(t *testing.T, n int, noAck bool, faults ...releases.FaultSpec) (*session, *killRuntime) {
	t.Helper()
	e, s := topologyEnv(t)
	kr := &killRuntime{fakeRuntime: e.Runtime.(*fakeRuntime)}
	e.Runtime = kr
	e.Workload = &releases.Workload{Faults: faults}
	if !noAck {
		e.Invariants = []releases.Invariant{{ID: "acked", Expect: map[string]map[string]any{"ackedPresent": {"table": "orders", "key": "id"}}}}
	}
	for i := 0; i < n; i++ {
		if err := s.startReplica(context.Background(), "api", "old"); err != nil {
			t.Fatal(err)
		}
	}
	return s, kr
}

func outcome(class string, done time.Time) workload.Outcome {
	return workload.Outcome{Class: class, Done: done}
}

// RL-FR-19, RL-FR-20: with a single replica the interrupt kills it during the window, the lab restarts
// it at once and records the loss (replicas 1 -> 0), the recovery time and the requests that failed
// after the kill; a replica that does not become healthy again is an observed failure.
func TestWorkerInterruptSingleReplica(t *testing.T) {
	ctx := context.Background()
	s, kr := interruptSession(t, 1, false, releases.FaultSpec{ID: "kill-api", Kind: "workerInterrupt", Target: "api", AtStep: 2})
	if s.workerInterrupts(1) != nil {
		t.Fatal("no interrupt declared for step 1")
	}
	wi := s.workerInterrupts(2)
	if wi == nil {
		t.Fatalf("interrupt not prepared: %v", s.trace.Unsupported)
	}
	victim := s.l.Replicas("api", "")[0].Name
	before := time.Now()
	wi.hook()(ctx)
	if len(kr.kills) != 1 || kr.kills[0] != victim {
		t.Fatalf("kills %v", kr.kills)
	}
	reps := s.l.Replicas("api", "")
	if len(reps) != 1 || reps[0].Name == victim {
		t.Fatalf("single replica must be restarted at once: %+v", reps)
	}
	inj := eventsOf(s.trace, "fault.injected")
	if len(inj) != 1 || inj[0].Action != "workerInterrupt" || !strings.Contains(inj[0].Detail, "SIGKILL "+victim) || !strings.Contains(inj[0].Detail, "replicas 1 -> 0") {
		t.Fatalf("injected %+v", inj)
	}
	wi.outs = []workload.Outcome{
		outcome(workload.OK, before.Add(-time.Second)),
		outcome(workload.Transport, before.Add(-time.Second)),
		outcome(workload.Transport, time.Now().Add(time.Second)),
		outcome(workload.OK, time.Now().Add(time.Second)),
	}
	if err := wi.finish(ctx); err != nil {
		t.Fatal(err)
	}
	rec := eventsOf(s.trace, "fault.recovered")
	if len(rec) != 1 || !strings.Contains(rec[0].Detail, "single replica "+victim+" restarted") || !strings.Contains(rec[0].Detail, "1 requests failed after the kill") {
		t.Fatalf("recovered %+v", rec)
	}
	if len(s.l.Replicas("api", "")) != 1 || len(s.trace.Unsupported) != 0 || len(s.uninjectedFaults()) != 0 {
		t.Fatalf("replicas %d unsupported %v uninjected %v", len(s.l.Replicas("api", "")), s.trace.Unsupported, s.uninjectedFaults())
	}

	// The restarted replica never becomes healthy: observed failure of the revision, not infra.
	defer func(d time.Duration) { healthTimeout = d }(healthTimeout)
	healthTimeout = 300 * time.Millisecond
	s2, kr2 := interruptSession(t, 1, false, releases.FaultSpec{ID: "kill-api", Kind: "workerInterrupt", Target: "api", AtStep: 1})
	wi2 := s2.workerInterrupts(1)
	kr2.port = 1 // nothing listens: the restart is not healthy
	kr2.fakeRuntime.Runtime = &logsRuntime{}
	wi2.hook()(ctx)
	err := wi2.finish(ctx)
	var uh *unhealthyError
	if !errors.As(err, &uh) {
		t.Fatalf("unhealthy restart: %v", err)
	}
	s2.faultError(1, err)
	if s2.trace.Failure == "" || s2.trace.InfraError != "" {
		t.Fatalf("failure %q infra %q", s2.trace.Failure, s2.trace.InfraError)
	}
	s2.faultError(1, errors.New("docker engine unreachable"))
	if s2.trace.InfraError == "" {
		t.Fatal("a runtime error is an infrastructure error")
	}
}

// logsRuntime answers Logs for replicas that never become healthy.
type logsRuntime struct{ lab.Runtime }

func (logsRuntime) Logs(context.Context, *lab.Lab, *lab.Instance) (string, error) { return "", nil }

// RL-FR-19: with several replicas exactly one (the first) is killed, the others serve the rest of the
// window (the runner's targets no longer include the killed one) and the killed replica is restarted
// after the window.
func TestWorkerInterruptSeveralReplicas(t *testing.T) {
	ctx := context.Background()
	s, kr := interruptSession(t, 2, false, releases.FaultSpec{ID: "kill-api", Kind: "workerInterrupt", Target: "api", AtStep: 1})
	wi := s.workerInterrupts(1)
	first := s.l.Replicas("api", "")[0].Name
	starts := kr.seq
	wi.hook()(ctx)
	if len(kr.kills) != 1 || kr.kills[0] != first {
		t.Fatalf("kills %v, want only %s", kr.kills, first)
	}
	if kr.seq != starts {
		t.Fatal("with several replicas nothing is restarted during the window")
	}
	if ts := s.targets("api", ""); len(ts) != 1 {
		t.Fatalf("traffic must reroute to the remaining replica: %+v", ts)
	}
	if inj := eventsOf(s.trace, "fault.injected"); len(inj) != 1 || !strings.Contains(inj[0].Detail, "replicas 2 -> 1") {
		t.Fatalf("injected %+v", inj)
	}
	if err := wi.finish(ctx); err != nil {
		t.Fatal(err)
	}
	if kr.seq != starts+1 || len(s.l.Replicas("api", "")) != 2 {
		t.Fatalf("killed replica must be restarted after the window: %d starts, %d replicas", kr.seq-starts, len(s.l.Replicas("api", "")))
	}
	rec := eventsOf(s.trace, "fault.recovered")
	if len(rec) != 1 || !strings.Contains(rec[0].Detail, "rerouted to 1 remaining replica") || !strings.Contains(rec[0].Detail, "restarted after the window") {
		t.Fatalf("recovered %+v", rec)
	}
}

// RL-FR-19, RL-FR-20: an interrupt that cannot be verified or injected is UNSUPPORTED and never
// reported as injected: no ackedPresent invariant, infrastructure or unknown target, no running
// replica, or a kill the runtime refuses. A nil interruption is inert.
func TestWorkerInterruptUnsupported(t *testing.T) {
	ctx := context.Background()
	f := releases.FaultSpec{ID: "kill-api", Kind: "workerInterrupt", Target: "api", AtStep: 1}

	s, kr := interruptSession(t, 1, true, f)
	if s.workerInterrupts(1) != nil || len(kr.kills) != 0 || !strings.Contains(strings.Join(s.trace.Unsupported, ""), "no ackedPresent invariant") {
		t.Fatalf("without ackedPresent: %v", s.trace.Unsupported)
	}

	s, _ = interruptSession(t, 1, false, releases.FaultSpec{ID: "kill-db", Kind: "workerInterrupt", Target: "postgres", AtStep: 1},
		releases.FaultSpec{ID: "kill-ghost", Kind: "workerInterrupt", Target: "ghost", AtStep: 1})
	s.l.Instances["rl-x-postgres"] = &lab.Instance{Name: "rl-x-postgres", Role: "database", Alias: "postgres"}
	if s.workerInterrupts(1) != nil {
		t.Fatal("infrastructure and unknown targets are not interrupted")
	}
	un := strings.Join(s.trace.Unsupported, "\n")
	if !strings.Contains(un, "postgres is infrastructure") || !strings.Contains(un, "no lab instance ghost") {
		t.Fatalf("unsupported:\n%s", un)
	}

	s, _ = interruptSession(t, 0, false, f)
	if s.workerInterrupts(1) != nil || !strings.Contains(strings.Join(s.trace.Unsupported, ""), "no running replica of api") {
		t.Fatalf("no replica: %v", s.trace.Unsupported)
	}

	s, kr = interruptSession(t, 1, false, f)
	kr.killErr = errors.New("kill refused")
	wi := s.workerInterrupts(1)
	wi.hook()(ctx)
	if err := wi.finish(ctx); err != nil {
		t.Fatal(err)
	}
	if s.injected["kill-api"] || len(eventsOf(s.trace, "fault.injected")) != 0 || !strings.Contains(strings.Join(s.trace.Unsupported, ""), "not injected: kill refused") {
		t.Fatalf("refused kill: injected %v unsupported %v", s.injected, s.trace.Unsupported)
	}
	if un := strings.Join(s.uninjectedFaults(), ""); !strings.Contains(un, "kill-api (workerInterrupt)") || strings.Contains(un, "not injected inside a lab run") {
		t.Fatalf("uninjected %s", un)
	}

	var none *interruption
	if none.hook() != nil || none.finish(ctx) != nil {
		t.Fatal("nil interruption must be inert")
	}
}

// RL-FR-19: the replica restarted after a single-replica interrupt rejoins the topology as the same
// version with a fresh index, so the plan's next rolling step finds it; a topology of one replica
// allows exactly one deploy step, interrupt or not.
func TestWorkerInterruptRestartKeepsTopology(t *testing.T) {
	ctx := context.Background()
	s, _ := interruptSession(t, 1, false, releases.FaultSpec{ID: "kill-api", Kind: "workerInterrupt", Target: "api", AtStep: 1})
	victim := s.l.Replicas("api", "old")[0]
	wi := s.workerInterrupts(1)
	wi.hook()(ctx)
	if err := wi.finish(ctx); err != nil {
		t.Fatal(err)
	}
	olds := s.l.Replicas("api", "old")
	if len(olds) != 1 || olds[0].Name == victim.Name || olds[0].Index == victim.Index || olds[0].Role != "service" {
		t.Fatalf("restarted replica %+v (victim %+v)", olds, victim)
	}
	if err := s.apply(ctx, 2, "deploy:api"); err != nil {
		t.Fatalf("deploy after the interrupt: %v", err)
	}
	if len(s.l.Replicas("api", "old")) != 0 || len(s.l.Replicas("api", "new")) != 1 {
		t.Fatalf("after deploy: old %d new %d", len(s.l.Replicas("api", "old")), len(s.l.Replicas("api", "new")))
	}
	if err := s.apply(ctx, 3, "deploy:api"); err == nil || !strings.Contains(err.Error(), "no old replicas left") {
		t.Fatalf("a one-replica topology has a single deploy step: %v", err)
	}
}
