package rehearsal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// Faults injected in a lab run (RL-FR-19, ADR 0007).
//
//   - crash: at a step boundary one replica is killed and replaced by the same version.
//   - delay: network latency added per direction by the lab-owned delay proxy in front of the target
//     (mode proxy-latency) for durationMs during the step's traffic window.
//   - stall: every process of the target is frozen for durationMs (mode pause). A runtime that cannot
//     pause (the kube lab) holds every chunk forwarded to the target in its delay proxy instead
//     (mode proxy-stall): peers hang as with a pause, but the target's own processes and outbound
//     traffic keep running.
//   - timeout: the target is cut from the lab network for durationMs (mode partition).
//   - workerInterrupt: one replica of the target is killed (SIGKILL) while the step's traffic window
//     runs; a single replica is restarted at once, with several the others serve the rest of the
//     window and the killed one is restarted after it. The checkpoint's ackedPresent check verifies
//     that no acknowledged write was lost (RL-FR-20).
//   - partialBackfill: see migrate.
//
// A fault the lab cannot inject is UNSUPPORTED with its reason, never reported as injected; declared
// faults a complete run never injected keep the run from passing.

// faultKind maps schema fault kinds and their legacy aliases onto the lab's implementations.
func faultKind(k string) string {
	switch k {
	case "crash", "kill-replica":
		return "crash"
	case "partialBackfill", "backfill-interrupt":
		return "partialBackfill"
	}
	return k
}

// defaultFaultMs is the duration of a delay/stall/timeout fault without durationMs.
const defaultFaultMs = 3000

// frontProxyTargets declares a delay proxy for every container a delay fault targets (all versions of
// a targeted service: the first replica may be either version) and, when the runtime stalls in the
// proxy (stallViaProxy, the kube lab), for every stall target too. A target without a declared port
// cannot be proxied: it is left as is and noted; its fault is then UNSUPPORTED at run time.
func frontProxyTargets(m *lab.Manifest, faults []releases.FaultSpec, stallViaProxy bool) []string {
	var notes []string
	for _, f := range faults {
		k := faultKind(f.Kind)
		if k != "delay" && (k != "stall" || !stallViaProxy) {
			continue
		}
		for i := range m.Containers {
			c := &m.Containers[i]
			svc := c.Role == "service" || c.Role == "worker"
			if (svc && c.Service != f.Target) || (!svc && c.Name != f.Target) || c.Role == "migration" {
				continue
			}
			if c.Port == 0 {
				notes = append(notes, fmt.Sprintf("%s fault %s: %s declares no port, so no delay proxy can front it (the fault is UNSUPPORTED)", k, f.ID, c.Name))
				continue
			}
			c.LatencyProxy = true
		}
	}
	return notes
}

// faultTarget resolves a fault target: the first replica of an in-scope service, else the lab
// container declared under that name (infrastructure or an out-of-scope service).
func (s *session) faultTarget(target string) *lab.Instance {
	if reps := s.l.Replicas(target, ""); len(reps) > 0 {
		return reps[0]
	}
	return s.l.ByAlias(target)
}

// netFault is how one timed fault kind is started, healed and described.
type netFault struct {
	start, stop func(ctx context.Context, l *lab.Lab, in *lab.Instance) error
	mode, how   string
}

func (s *session) netFaultOf(f releases.FaultSpec) (netFault, string) {
	rt := s.env.Runtime
	switch faultKind(f.Kind) {
	case "delay":
		if f.LatencyMs <= 0 {
			return netFault{}, "declares no latencyMs"
		}
		lat, jit := f.LatencyMs, f.JitterMs
		return netFault{
			start: func(ctx context.Context, l *lab.Lab, in *lab.Instance) error {
				return rt.SetLatency(ctx, l, in, lat, jit)
			},
			stop: func(ctx context.Context, l *lab.Lab, in *lab.Instance) error { return rt.SetLatency(ctx, l, in, 0, 0) },
			mode: "proxy-latency", how: fmt.Sprintf("added %d ms latency (jitter %d ms) per direction to", lat, jit),
		}, ""
	case "stall":
		if lab.StallsThroughProxy(rt) {
			return netFault{start: rt.Freeze, stop: rt.Thaw, mode: "proxy-stall", how: "held all traffic forwarded through the delay proxy to"}, ""
		}
		return netFault{start: rt.Freeze, stop: rt.Thaw, mode: "pause", how: "froze"}, ""
	case "timeout":
		return netFault{start: rt.Partition, stop: rt.Heal, mode: "partition", how: "partitioned"}, ""
	}
	return netFault{}, "not a timed fault"
}

// isNetFault reports whether a fault kind is started for a step's traffic window.
func isNetFault(k string) bool { return k == "delay" || k == "stall" || k == "timeout" }

// netFaults starts the delay, stall and timeout faults declared for a step; they stay active during
// the step's traffic window and are healed after durationMs. A delay slows every forwarded chunk
// in both directions through the target's delay proxy; a stall freezes the target (peers' requests
// hang); a timeout partitions it (peers' requests time out). The returned heal waits for the faults
// to end and reports a target that could not be restored (the lab is then unusable: infrastructure
// error). Faults the runtime cannot inject are UNSUPPORTED, never silently skipped.
func (s *session) netFaults(ctx context.Context, step int) func() error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []string
	for _, f := range s.env.Workload.Faults {
		k := faultKind(f.Kind)
		if !isNetFault(k) || f.AtStep != step {
			continue
		}
		nf, why := s.netFaultOf(f)
		if why != "" {
			s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("fault %s (%s) at step %d %s", f.ID, k, step, why))
			continue
		}
		in := s.faultTarget(f.Target)
		if in == nil {
			s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("fault %s (%s) at step %d: no lab instance %s", f.ID, k, step, f.Target))
			continue
		}
		if err := nf.start(ctx, s.l, in); err != nil {
			s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("fault %s (%s) at step %d on %s not injected: %v", f.ID, k, step, in.Name, err))
			continue
		}
		dur := time.Duration(f.DurationMs) * time.Millisecond
		if dur <= 0 {
			dur = defaultFaultMs * time.Millisecond
		}
		s.markInjected(f.ID)
		s.env.emit(s.trace, Event{Kind: "fault.injected", Step: step, Action: k, Detail: fmt.Sprintf("mode %s: %s %s for %s", nf.mode, nf.how, in.Name, dur)})
		wg.Add(1)
		go func(id string, in *lab.Instance, stop func(context.Context, *lab.Lab, *lab.Instance) error) {
			defer wg.Done()
			select {
			case <-ctx.Done():
			case <-time.After(dur):
			}
			hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := stop(hctx, s.l, in); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Sprintf("fault %s: restoring %s failed: %v", id, in.Name, err))
				mu.Unlock()
			}
		}(f.ID, in, nf.stop)
	}
	return func() error {
		wg.Wait()
		if len(errs) > 0 {
			return fmt.Errorf("%s", strings.Join(errs, "; "))
		}
		for _, f := range s.env.Workload.Faults {
			if k := faultKind(f.Kind); isNetFault(k) && f.AtStep == step && s.injected[f.ID] {
				s.env.emit(s.trace, Event{Kind: "fault.healed", Step: step, Action: k, Detail: f.Target})
			}
		}
		return nil
	}
}

// faults injects the crash faults of a step boundary (kill one replica abruptly; it is replaced by
// the same version).
func (s *session) faults(ctx context.Context, step int) {
	for _, f := range s.env.Workload.Faults {
		if faultKind(f.Kind) != "crash" || f.AtStep != step {
			continue
		}
		reps := s.l.Replicas(f.Target, "")
		if len(reps) == 0 {
			continue
		}
		victim := reps[0]
		if err := s.env.Runtime.Kill(ctx, s.l, victim); err == nil {
			s.markInjected(f.ID)
			s.env.emit(s.trace, Event{Kind: "fault.injected", Step: step, Detail: "killed " + victim.Name})
			_ = s.startReplica(ctx, victim.Service, victim.Version)
		}
	}
}

// ---------- worker interruption inside a traffic window ----------

// interruption is the set of workerInterrupt faults of one step's traffic window.
type interruption struct {
	s      *session
	step   int
	faults []releases.FaultSpec
	mu     sync.Mutex
	kills  []kill
	err    error
	// outs are the window's outcomes (set by the window).
	outs []workload.Outcome
}

// kill is one replica killed by a workerInterrupt fault.
type kill struct {
	fault    string
	victim   *lab.Instance
	at       time.Time
	before   int
	after    int
	restored time.Duration // single replica: kill to healthy again
	restart  bool          // several replicas: restart after the window
}

// hasAckCheck reports whether an ackedPresent invariant verifies acknowledged writes (RL-FR-20).
func (s *session) hasAckCheck() bool {
	for _, inv := range s.env.Invariants {
		if _, ok := inv.Expect["ackedPresent"]; ok {
			return true
		}
	}
	return false
}

// workerInterrupts prepares the workerInterrupt faults declared for a step. It returns nil when there
// is nothing to inject. Faults whose acknowledged writes cannot be verified (no ackedPresent
// invariant) or whose target is not an application replica are UNSUPPORTED.
func (s *session) workerInterrupts(step int) *interruption {
	var fs []releases.FaultSpec
	for _, f := range s.env.Workload.Faults {
		if faultKind(f.Kind) != "workerInterrupt" || f.AtStep != step {
			continue
		}
		switch {
		case !s.hasAckCheck():
			s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("fault %s (workerInterrupt) at step %d: no ackedPresent invariant verifies acknowledged writes, so the interruption is not tested", f.ID, step))
		case s.env.Inventory == nil || s.env.service(f.Target) == nil:
			why := "no lab instance " + f.Target
			if s.l.ByAlias(f.Target) != nil || len(s.l.Replicas(f.Target, "")) > 0 {
				why = f.Target + " is infrastructure or an out-of-scope container, not a replica of an in-scope service or worker"
			}
			s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("fault %s (workerInterrupt) at step %d: %s", f.ID, step, why))
		case len(s.l.Replicas(f.Target, "")) == 0:
			s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("fault %s (workerInterrupt) at step %d: no running replica of %s", f.ID, step, f.Target))
		default:
			fs = append(fs, f)
		}
	}
	if len(fs) == 0 {
		return nil
	}
	return &interruption{s: s, step: step, faults: fs}
}

// hook kills one replica per fault while the window's traffic runs. A single replica is restarted at
// once and its recovery time recorded; with several replicas the others keep serving (the runner
// only picks running replicas) and the killed one is restarted by finish. A nil interruption has no
// hook.
func (w *interruption) hook() func(context.Context) {
	if w == nil {
		return nil
	}
	return func(ctx context.Context) {
		s := w.s
		for _, f := range w.faults {
			reps := s.l.Replicas(f.Target, "")
			if len(reps) == 0 {
				w.unsupported(fmt.Sprintf("fault %s (workerInterrupt) at step %d: no running replica of %s at the kill", f.ID, w.step, f.Target))
				continue
			}
			victim := reps[0]
			at := time.Now()
			if err := s.env.Runtime.Kill(ctx, s.l, victim); err != nil {
				w.unsupported(fmt.Sprintf("fault %s (workerInterrupt) at step %d on %s not injected: %v", f.ID, w.step, victim.Name, err))
				continue
			}
			k := kill{fault: f.ID, victim: victim, at: at, before: len(reps), after: len(s.l.Replicas(f.Target, ""))}
			w.mu.Lock()
			s.markInjected(f.ID)
			s.env.emit(s.trace, Event{Kind: "fault.injected", Step: w.step, Action: "workerInterrupt",
				Detail: fmt.Sprintf("SIGKILL %s during the traffic window (%s replicas %d -> %d)", victim.Name, f.Target, k.before, k.after)})
			w.mu.Unlock()
			if k.after > 0 {
				k.restart = true
			} else if err := s.startReplica(ctx, victim.Service, victim.Version); err != nil {
				w.fail(fmt.Errorf("fault %s: restarting %s after the interrupt: %w", f.ID, victim.Name, err))
			} else {
				k.restored = time.Since(at)
			}
			w.mu.Lock()
			w.kills = append(w.kills, k)
			w.mu.Unlock()
		}
	}
}

func (w *interruption) unsupported(msg string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.s.trace.Unsupported = append(w.s.trace.Unsupported, msg)
}

func (w *interruption) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err == nil {
		w.err = err
	}
}

// finish runs after the window: it restarts replicas killed among several, records each recovery
// (fault.recovered: recovery time, reroute, requests failed after the kill) and returns a replica
// that did not become healthy again (an *unhealthyError: observed failure of the revision) or a
// runtime error (infrastructure). A nil interruption finishes at once.
func (w *interruption) finish(ctx context.Context) error {
	if w == nil {
		return nil
	}
	s := w.s
	w.mu.Lock()
	kills := append([]kill(nil), w.kills...)
	w.mu.Unlock()
	for _, k := range kills {
		failed := 0
		for _, o := range w.outs {
			if !o.Done.Before(k.at) && (o.Class == workload.Transport || o.Class == workload.ServerError || o.Class == workload.Unexpected) {
				failed++
			}
		}
		var detail string
		var took time.Duration
		switch {
		case k.restart:
			start := time.Now()
			if err := s.startReplica(ctx, k.victim.Service, k.victim.Version); err != nil {
				w.fail(fmt.Errorf("fault %s: restarting %s after the window: %w", k.fault, k.victim.Name, err))
				continue
			}
			took = time.Since(start)
			detail = fmt.Sprintf("rerouted to %d remaining replica(s) for the rest of the window; %s restarted after the window in %d ms", k.after, k.victim.Name, took.Milliseconds())
		case k.restored > 0:
			took = k.restored
			detail = fmt.Sprintf("single replica %s restarted, healthy %d ms after the kill", k.victim.Name, took.Milliseconds())
		default:
			continue // restart failed: reported by the error below
		}
		s.env.emit(s.trace, Event{Kind: "fault.recovered", Step: w.step, Action: "workerInterrupt", DurationMs: took.Milliseconds(),
			Detail: fmt.Sprintf("%s; %d requests failed after the kill", detail, failed)})
	}
	return w.err
}

// faultError records the error of a fault's recovery: a replica that never became healthy again is
// an observed failure of the revision; anything else is an infrastructure error.
func (s *session) faultError(step int, err error) {
	var uh *unhealthyError
	if errors.As(err, &uh) {
		s.trace.Failure = fmt.Sprintf("step %d: %v", step, err)
		return
	}
	s.trace.InfraError = fmt.Sprintf("step %d: %v", step, err)
}

func (s *session) markInjected(id string) {
	if s.injected == nil {
		s.injected = map[string]bool{}
	}
	s.injected[id] = true
}

// uninjectedFaults lists declared faults a completed run never injected: their behaviour was not
// tested, so the run cannot pass (RL-FR-19).
func (s *session) uninjectedFaults() []string {
	var out []string
	for _, f := range s.env.Workload.Faults {
		if s.injected[f.ID] {
			continue
		}
		out = append(out, fmt.Sprintf("fault %s (%s) targeting %s at step %d was declared but never injected in this run", f.ID, faultKind(f.Kind), f.Target, f.AtStep))
	}
	return out
}
