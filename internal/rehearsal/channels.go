package rehearsal

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// Event channels, cache and network faults in the lab (RL-FR-16, RL-FR-17, RL-FR-19).
//
// Events: the workload's publish actions simulate producers. An event class is published only while
// a producer of it is active in the lab (a service version whose approved contract writes it, or no
// in-scope writer at all: an external producer). When the last active producer of a class retires,
// the next window still delivers one batch of that class as pending old events, so the versions now
// consuming the channel read old events left in the queue. On channels whose contracts allow
// duplicates every second event is delivered twice with the same message id. After each window the
// rehearsal waits for the channels to drain and records their depth for the oracle (queueLag,
// ackedPresent of routed events).

// settleTimeout bounds how long a window waits for its channels to drain before the oracle runs.
var settleTimeout = 20 * time.Second

// drainTimeout bounds a drain:<channel> plan action.
var drainTimeout = 60 * time.Second

// settleGrace lets consumers that acknowledge before writing finish their write once drained.
var settleGrace = 500 * time.Millisecond

// flagKey is the cache key a flag is mirrored to when the lab runs a Redis cache.
func flagKey(name string) string { return "rolloutlab:flag:" + name }

// eventModel is what the rehearsal knows about event channels from the approved contracts.
type eventModel struct {
	// writers maps an event class to the service versions whose contracts write it.
	writers map[string][]inventory.VersionUsage
	// duplicates are the channels on which some contract allows duplicate delivery.
	duplicates map[string]bool
}

func newEventModel(inv *inventory.Inventory) eventModel {
	m := eventModel{writers: map[string][]inventory.VersionUsage{}, duplicates: map[string]bool{}}
	if inv == nil {
		return m
	}
	for _, u := range inv.Usage {
		for _, c := range u.Channels {
			if c.Kind != "queue" {
				continue
			}
			if c.Writes != "" {
				m.writers[c.Writes] = append(m.writers[c.Writes], inventory.VersionUsage{Service: u.Service, Version: u.Version})
			}
			if c.DuplicatesAllowed {
				m.duplicates[c.Channel] = true
			}
		}
	}
	return m
}

// produced reports whether an event class has an active producer in the given topology.
func (m eventModel) produced(class string, active map[string][]string) bool {
	ws := m.writers[class]
	if class == "" || len(ws) == 0 {
		return true // no in-scope writer: the workload stands in for an external producer
	}
	for _, w := range ws {
		for _, v := range active[w.Service] {
			if v == w.Version {
				return true
			}
		}
	}
	return false
}

// shapeEvents gates the window's publish requests by producer activity, marks pending old events
// (classes whose producers all retired since the previous window) and duplicate deliveries. It
// returns the classes produced in this topology (prev for the next window) and the pending classes.
func (m eventModel) shapeEvents(reqs []workload.Request, classes []string, active map[string][]string, prev map[string]bool) (map[string]bool, []string) {
	produced := map[string]bool{}
	for _, c := range classes {
		produced[c] = m.produced(c, active)
	}
	pending := map[string]bool{}
	for i := range reqs {
		q := &reqs[i]
		if q.Kind != "publish" {
			continue
		}
		on, seen := produced[q.EventClass]
		if !seen {
			on = m.produced(q.EventClass, active)
			produced[q.EventClass] = on
		}
		if !on {
			if prev[q.EventClass] {
				q.Pending = true
				pending[q.EventClass] = true
			} else {
				q.Kind, q.SkipReason = "skip", "no active producer writes "+q.EventClass
				continue
			}
		}
		if m.duplicates[q.Channel] && q.Seq%2 == 1 {
			q.Duplicate = true
		}
	}
	return produced, sortedKeys(pending)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// eventChannels returns the channels of the workload's publish actions.
func (e *Env) eventChannels() []string {
	chs, _ := e.publishes()
	return chs
}

// publishes returns the channels and event classes of the workload's publish actions.
func (e *Env) publishes() ([]string, []string) {
	chs, classes := map[string]bool{}, map[string]bool{}
	if e.Workload != nil {
		for _, a := range e.Workload.Actors {
			for _, x := range a.Actions {
				if x.Kind == "publish" && x.Channel != "" {
					chs[x.Channel] = true
					classes[x.EventClass] = true
				}
			}
		}
	}
	return sortedKeys(chs), sortedKeys(classes)
}

// connectChannels attaches the session to the lab broker and cache, if the lab runs them.
func (s *session) connectChannels() {
	s.events = newEventModel(s.env.Inventory)
	s.broker = lab.NewBroker(s.env.Runtime, s.l)
	s.cache = lab.NewCache(s.env.Runtime, s.l)
	if s.runner != nil && s.broker != nil {
		s.runner.Publisher = s.broker
	}
}

// ensureChannels makes sure a queue receives every event channel of the workload.
func (s *session) ensureChannels(ctx context.Context) error {
	if s.broker == nil {
		return nil
	}
	for _, ch := range s.env.eventChannels() {
		created, err := s.broker.Ensure(ctx, ch)
		if err != nil {
			return fmt.Errorf("event channel %s: %w", ch, err)
		}
		if created {
			s.env.emit(s.trace, Event{Kind: "events.channel", Detail: "declared durable queue " + ch + " (no consumer had declared it)"})
		}
	}
	return nil
}

// mirrorFlag writes a flag to the lab cache (when there is one) next to the flags table, so
// replicas reading flags from either source see the toggle (RL-FR-17).
func (s *session) mirrorFlag(ctx context.Context, name string, on bool) error {
	if s.cache == nil {
		return nil
	}
	v := "0"
	if on {
		v = "1"
	}
	return s.cache.Set(ctx, flagKey(name), v)
}

// settle waits for the window's event channels to drain and returns their depths for the oracle.
// nil means no broker observation.
func (s *session) settle(ctx context.Context, step int, reqs []workload.Request) map[string]int {
	if s.broker == nil {
		return nil
	}
	chs := s.env.eventChannels()
	if len(chs) == 0 {
		return nil
	}
	depths, drained := s.broker.WaitDrained(ctx, chs, settleTimeout)
	if drained {
		time.Sleep(settleGrace)
	}
	parts := make([]string, 0, len(depths))
	for _, ch := range chs {
		parts = append(parts, fmt.Sprintf("%s=%d", ch, depths[ch]))
	}
	detail := "channels drained: " + strings.Join(parts, ", ")
	if !drained {
		detail = fmt.Sprintf("channels not drained within %s: %s", settleTimeout, strings.Join(parts, ", "))
	}
	s.env.emit(s.trace, Event{Kind: "events.settled", Step: step, Detail: detail})
	return depths
}

// drain waits until a channel holds no pending events (plan action drain:<channel>). A channel that
// never drains is an observed failure of the consumers under test.
func (s *session) drain(ctx context.Context, step int, channel string) error {
	if s.broker == nil {
		s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("step %d drain:%s: the lab has no RabbitMQ broker", step, channel))
		return nil
	}
	depths, drained := s.broker.WaitDrained(ctx, []string{channel}, drainTimeout)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if depths[channel] < 0 {
		return fmt.Errorf("drain %s: queue depth not observable", channel)
	}
	if !drained {
		return &stepFailure{fmt.Sprintf("channel %s not drained within %s: %d events pending", channel, drainTimeout, depths[channel])}
	}
	s.env.emit(s.trace, Event{Kind: "events.drained", Step: step, Action: "drain:" + channel})
	return nil
}

// invalidate deletes a cache channel's keys (plan action invalidate:<channel>) and records the
// invalidation phase (RL-T-16).
func (s *session) invalidate(ctx context.Context, step int, channel string) error {
	if s.cache == nil {
		s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("step %d invalidate:%s: the lab has no Redis-protocol cache", step, channel))
		return nil
	}
	n, err := s.cache.Invalidate(ctx, channel)
	if err != nil {
		return fmt.Errorf("invalidate %s: %w", channel, err)
	}
	s.env.emit(s.trace, Event{Kind: "cache.invalidated", Step: step, Action: "invalidate:" + channel,
		Detail: fmt.Sprintf("invalidation phase: %d keys of %s (key %q and prefix %q) deleted", n, channel, channel, channel+":")})
	return nil
}

// unsupportedOutcomes records actions the lab could not execute: a run with such outcomes is never
// PASS (RL-FR-16: publish without a broker, sqlRead).
func (s *session) unsupportedOutcomes(step int, outs []workload.Outcome) {
	seen := map[string]bool{}
	for _, x := range s.trace.Unsupported {
		seen[x] = true
	}
	for _, o := range outs {
		if o.Class != workload.Unsupported {
			continue
		}
		msg := fmt.Sprintf("action %s (%s): %s", o.Action, o.Kind, o.Detail)
		if !seen[msg] {
			seen[msg] = true
			s.trace.Unsupported = append(s.trace.Unsupported, msg)
		}
	}
}

// ---------- faults (RL-FR-19) ----------

// Fault kinds of the workload schema and their legacy aliases.
func faultKind(k string) string {
	switch k {
	case "crash", "kill-replica":
		return "crash"
	case "partialBackfill", "backfill-interrupt":
		return "partialBackfill"
	}
	return k
}

// defaultFaultMs is the duration of a delay/timeout fault without durationMs.
const defaultFaultMs = 3000

// faultTarget resolves a fault target: the first replica of an in-scope service, else the lab
// container declared under that name (infrastructure or an out-of-scope service).
func (s *session) faultTarget(target string) *lab.Instance {
	if reps := s.l.Replicas(target, ""); len(reps) > 0 {
		return reps[0]
	}
	return s.l.ByAlias(target)
}

// netFaults starts the delay and timeout faults declared for a step; they stay active during the
// step's traffic window and are healed after durationMs. A delay freezes the target (peers' requests
// stall for up to durationMs); a timeout partitions it from the lab network (peers' requests time
// out). The returned heal waits for the faults to end and reports a target that could not be
// restored (the lab is then unusable: infrastructure error). Faults the runtime cannot inject are
// UNSUPPORTED, never silently skipped.
func (s *session) netFaults(ctx context.Context, step int) func() error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []string
	for _, f := range s.env.Workload.Faults {
		k := faultKind(f.Kind)
		if (k != "delay" && k != "timeout") || f.AtStep != step {
			continue
		}
		in := s.faultTarget(f.Target)
		if in == nil {
			s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("fault %s (%s) at step %d: no lab instance %s", f.ID, k, step, f.Target))
			continue
		}
		start, stop := s.env.Runtime.Freeze, s.env.Runtime.Thaw
		how := "froze"
		if k == "timeout" {
			start, stop = s.env.Runtime.Partition, s.env.Runtime.Heal
			how = "partitioned"
		}
		if err := start(ctx, s.l, in); err != nil {
			s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("fault %s (%s) at step %d on %s not injected: %v", f.ID, k, step, in.Name, err))
			continue
		}
		dur := time.Duration(f.DurationMs) * time.Millisecond
		if dur <= 0 {
			dur = defaultFaultMs * time.Millisecond
		}
		s.markInjected(f.ID)
		s.env.emit(s.trace, Event{Kind: "fault.injected", Step: step, Action: k, Detail: fmt.Sprintf("%s %s for %s", how, in.Name, dur)})
		wg.Add(1)
		go func(f string, in *lab.Instance) {
			defer wg.Done()
			select {
			case <-ctx.Done():
			case <-time.After(dur):
			}
			hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := stop(hctx, s.l, in); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Sprintf("fault %s: restoring %s failed: %v", f, in.Name, err))
				mu.Unlock()
			}
		}(f.ID, in)
	}
	return func() error {
		wg.Wait()
		if len(errs) > 0 {
			return fmt.Errorf("%s", strings.Join(errs, "; "))
		}
		for _, f := range s.env.Workload.Faults {
			if k := faultKind(f.Kind); (k == "delay" || k == "timeout") && f.AtStep == step && s.injected[f.ID] {
				s.env.emit(s.trace, Event{Kind: "fault.healed", Step: step, Action: k, Detail: f.Target})
			}
		}
		return nil
	}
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
		switch faultKind(f.Kind) {
		case "workerInterrupt":
			out = append(out, fmt.Sprintf("fault %s (workerInterrupt) is not injected inside a lab run (worker loss is exercised by campaign lease recovery only)", f.ID))
		default:
			out = append(out, fmt.Sprintf("fault %s (%s) targeting %s at step %d was declared but never injected in this run", f.ID, faultKind(f.Kind), f.Target, f.AtStep))
		}
	}
	return out
}
