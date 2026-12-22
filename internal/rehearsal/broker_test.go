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

// fakeBroker is an in-memory lab.EventBroker: fixed depths, drained flag and partitions; Ensure
// reports created channels and fails for the configured ones.
type fakeBroker struct {
	mu        sync.Mutex
	depths    map[string]int
	drained   bool
	parts     map[string][]int
	created   map[string]bool
	ensureErr map[string]error
	ensured   []string
	routes    map[string]lab.ChannelRoute
	waits     int
	closed    bool
}

func (b *fakeBroker) Publish(context.Context, string, workload.Event) (bool, error) { return true, nil }
func (b *fakeBroker) Engine() string                                                { return lab.EngineRabbitMQ }
func (b *fakeBroker) SetRoutes(r map[string]lab.ChannelRoute)                       { b.routes = r }
func (b *fakeBroker) Ensure(_ context.Context, ch string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.ensureErr[ch]; err != nil {
		return false, err
	}
	b.ensured = append(b.ensured, ch)
	return b.created[ch], nil
}
func (b *fakeBroker) Depths(context.Context, []string) map[string]int { return b.depths }
func (b *fakeBroker) WaitDrained(_ context.Context, chs []string, _ time.Duration) (map[string]int, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.waits++
	out := map[string]int{}
	for _, ch := range chs {
		out[ch] = b.depths[ch]
	}
	return out, b.drained
}
func (b *fakeBroker) Partitions() map[string][]int { return b.parts }
func (b *fakeBroker) Close()                       { b.closed = true }

// publishWorkload is a workload whose actor publishes one event class per channel.
func publishWorkload(chs ...string) *releases.Workload {
	a := releases.WorkloadActor{ID: "producer", Target: "orders"}
	for _, ch := range chs {
		a.Actions = append(a.Actions, releases.WorkloadAction{ID: "pub-" + ch, Kind: "publish", Channel: ch, EventClass: ch + ".v1"})
	}
	// An HTTP action and a publish without a channel name no channel.
	a.Actions = append(a.Actions, releases.WorkloadAction{ID: "get", Kind: "http", Path: "/x"}, releases.WorkloadAction{ID: "nochan", Kind: "publish"})
	return &releases.Workload{Actors: []releases.WorkloadActor{a}}
}

func brokerSession(b *fakeBroker, chs ...string) *session {
	return &session{env: &Env{Workload: publishWorkload(chs...)}, broker: b, trace: &Trace{LabID: "l"}}
}

// RL-FR-16: the channels and event classes of a workload are those of its publish actions with a
// channel; a lab without a workload publishes nothing.
func TestPublishesFromWorkload(t *testing.T) {
	e := &Env{Workload: publishWorkload("payments", "orders")}
	chs, classes := e.publishes()
	if strings.Join(chs, ",") != "orders,payments" || strings.Join(classes, ",") != "orders.v1,payments.v1" {
		t.Fatalf("channels %v classes %v", chs, classes)
	}
	if chs, classes := (&Env{}).publishes(); len(chs) != 0 || len(classes) != 0 {
		t.Fatalf("no workload: %v %v", chs, classes)
	}
}

// RL-FR-16, RL-FR-17: after a window the lab waits for its channels to drain and reports every
// channel's depth (with partitions when the broker has them) to the oracle; channels that did not
// drain are reported as such, never as drained.
func TestSettleReportsDepths(t *testing.T) {
	old := settleGrace
	settleGrace = time.Millisecond
	t.Cleanup(func() { settleGrace = old })
	ctx := context.Background()

	b := &fakeBroker{depths: map[string]int{"orders": 0, "payments": 0}, drained: true, parts: map[string][]int{"orders": {0, 0}, "payments": {}}}
	s := brokerSession(b, "orders", "payments")
	d := s.settle(ctx, 2, nil)
	if d["orders"] != 0 || len(d) != 2 || len(s.partitions["orders"]) != 2 {
		t.Fatalf("depths %v partitions %v", d, s.partitions)
	}
	ev := eventsOf(s.trace, "events.settled")
	if len(ev) != 1 || ev[0].Step != 2 || ev[0].Detail != "channels drained: orders=0 (partitions [0 0]), payments=0" {
		t.Fatalf("settled events %+v", ev)
	}

	b2 := &fakeBroker{depths: map[string]int{"orders": 7}}
	s2 := brokerSession(b2, "orders")
	if d := s2.settle(ctx, 3, nil); d["orders"] != 7 {
		t.Fatalf("pending depth %v", d)
	}
	if ev := eventsOf(s2.trace, "events.settled"); len(ev) != 1 || !strings.HasPrefix(ev[0].Detail, "channels not drained within") || !strings.Contains(ev[0].Detail, "orders=7") {
		t.Fatalf("undrained events %+v", ev)
	}

	// A broker but no event channel in the workload: no observation, no wait.
	b3 := &fakeBroker{drained: true}
	s3 := &session{env: &Env{Workload: &releases.Workload{}}, broker: b3, trace: &Trace{}}
	if d := s3.settle(ctx, 1, nil); d != nil || b3.waits != 0 || len(s3.trace.Events) != 0 {
		t.Fatalf("no channels: %v waits %d", d, b3.waits)
	}
}

// RL-FR-16, RL-NFR-06: drain:<channel> passes only when the channel drained; a channel that keeps
// events is an observed FAIL of the consumers under test; an unobservable depth or a cancelled run is
// an infrastructure error (INCONCLUSIVE), never a pass.
func TestDrainOutcomes(t *testing.T) {
	ctx := context.Background()
	b := &fakeBroker{depths: map[string]int{"orders": 0}, drained: true}
	s := brokerSession(b, "orders")
	if err := s.drain(ctx, 4, "orders"); err != nil {
		t.Fatal(err)
	}
	if ev := eventsOf(s.trace, "events.drained"); len(ev) != 1 || ev[0].Action != "drain:orders" || ev[0].Step != 4 {
		t.Fatalf("drained events %+v", ev)
	}

	stuck := brokerSession(&fakeBroker{depths: map[string]int{"orders": 3}}, "orders")
	err := stuck.drain(ctx, 4, "orders")
	var sf *stepFailure
	if !errors.As(err, &sf) || !strings.Contains(err.Error(), "3 events pending") || recoveryErrStatus(err) != oracle.Fail {
		t.Fatalf("undrained channel: %v", err)
	}

	blind := brokerSession(&fakeBroker{depths: map[string]int{"orders": -1}}, "orders")
	err = blind.drain(ctx, 4, "orders")
	if err == nil || errors.As(err, &sf) || !strings.Contains(err.Error(), "not observable") || recoveryErrStatus(err) != oracle.Inconclusive {
		t.Fatalf("unobservable depth: %v", err)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := brokerSession(&fakeBroker{drained: true}, "orders").drain(cctx, 4, "orders"); !errors.Is(err, context.Canceled) || recoveryErrStatus(err) != oracle.Inconclusive {
		t.Fatalf("cancelled drain: %v", err)
	}
	if len(stuck.trace.Events)+len(blind.trace.Events) != 0 {
		t.Fatal("a failed drain is not reported as drained")
	}
}

// RL-FR-16: every event channel of the workload gets a queue before the old revision starts; a
// channel the broker had to declare itself is reported; a broker error is an infrastructure error.
func TestEnsureChannels(t *testing.T) {
	ctx := context.Background()
	b := &fakeBroker{created: map[string]bool{"orders": true}}
	s := brokerSession(b, "orders", "payments")
	if err := s.ensureChannels(ctx); err != nil {
		t.Fatal(err)
	}
	ev := eventsOf(s.trace, "events.channel")
	if strings.Join(b.ensured, ",") != "orders,payments" || len(ev) != 1 || !strings.Contains(ev[0].Detail, "declared rabbitmq channel orders") {
		t.Fatalf("ensured %v events %+v", b.ensured, ev)
	}
	bad := brokerSession(&fakeBroker{ensureErr: map[string]error{"payments": errors.New("403 access refused")}}, "orders", "payments")
	if err := bad.ensureChannels(ctx); err == nil || !strings.Contains(err.Error(), "event channel payments: 403 access refused") {
		t.Fatalf("ensure error: %v", err)
	}
}

// RL-FR-16, RL-FR-17: a lab running RabbitMQ gets a broker driver with the contract routes, and a
// lab running Redis a cache driver; a runner that already exists is rewired to both.
func TestConnectChannelsAttachesLabBroker(t *testing.T) {
	l := &lab.Lab{ID: "l", Instances: map[string]*lab.Instance{
		"l-rabbitmq": {Name: "l-rabbitmq", Role: "broker", Host: "127.0.0.1", Engine: lab.EngineRabbitMQ},
		"l-redis":    {Name: "l-redis", Role: "cache", Host: "127.0.0.1", Engine: lab.EngineRedis},
	}}
	inv := &inventory.Inventory{Usage: []inventory.VersionUsage{
		{Service: "billing", Version: "new", Channels: []inventory.ChannelUse{{Channel: "orders", Kind: "queue", Reads: []string{"Order.v1"}, Exchange: &releases.ExchangeDecl{Name: "ev", Type: "topic"}}}},
	}}
	s := &session{env: &Env{Runtime: plainRuntime{}, Inventory: inv}, l: l, trace: &Trace{}, runner: &workload.Runner{}}
	if err := s.connectChannels(); err != nil {
		t.Fatal(err)
	}
	if s.broker == nil || s.broker.Engine() != lab.EngineRabbitMQ || s.cache == nil || s.cache.Engine() != lab.EngineRedis {
		t.Fatalf("broker %v cache %v", s.broker, s.cache)
	}
	if s.runner.Publisher != s.broker || s.runner.Codec != s.topo.codecs || s.topo.routes["orders"].Exchange != "ev" {
		t.Fatalf("runner not rewired: %+v", s.runner)
	}
	// Without a broker or cache in the lab the runner keeps no publisher.
	s2 := &session{env: &Env{Runtime: plainRuntime{}}, l: &lab.Lab{Instances: map[string]*lab.Instance{}}, trace: &Trace{}, runner: &workload.Runner{}}
	if err := s2.connectChannels(); err != nil || s2.broker != nil || s2.cache != nil || s2.runner.Publisher != nil {
		t.Fatalf("no broker: %v %+v", err, s2.runner)
	}
}

// errCache is a cache whose writes and invalidations fail.
type errCache struct{ fakeCache }

func (errCache) Set(context.Context, string, string) error { return errors.New("cache write refused") }
func (errCache) InvalidateMatching(context.Context, []lab.KeyMatch) (int, error) {
	return 0, errors.New("cache scan refused")
}

// RL-FR-17: a flag turned off is mirrored as "0"; a cache that refuses the write, the seed or the
// invalidation is an error of the step (never a silently skipped mirror).
func TestCacheChannelErrors(t *testing.T) {
	ctx := context.Background()
	fc := &fakeCache{}
	s := &session{env: &Env{}, trace: &Trace{}, topo: newChannelTopology(cacheInv(), nil), cache: fc}
	if err := s.mirrorFlag(ctx, "new-shipping", false); err != nil || fc.set["cfg:flag:new-shipping"] != "0" {
		t.Fatalf("flag off: %v %v", err, fc.set)
	}
	bad := &session{env: &Env{}, trace: &Trace{}, topo: newChannelTopology(cacheInv(), nil), cache: &errCache{}}
	if err := bad.mirrorFlag(ctx, "new-shipping", true); err == nil || !strings.Contains(err.Error(), "cache write refused") {
		t.Fatalf("mirror error: %v", err)
	}
	if err := bad.seedCache(ctx); err == nil || !strings.Contains(err.Error(), "seed cache catalog:sku-1") {
		t.Fatalf("seed error: %v", err)
	}
	if err := bad.invalidate(ctx, 3, "catalog"); err == nil || !strings.Contains(err.Error(), "invalidate catalog: cache scan refused") || len(bad.trace.Events) != 0 {
		t.Fatalf("invalidate error: %v events %+v", err, bad.trace.Events)
	}
}
