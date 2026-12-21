package rehearsal

import (
	"context"
	"fmt"
	"sort"
	"strings"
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
