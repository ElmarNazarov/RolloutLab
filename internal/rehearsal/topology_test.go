package rehearsal

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal/rehearsaltest"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

const orderAvro = `{"type": "record", "name": "Order", "fields": [{"name": "id", "type": "long"}]}`

// RL-FR-16: the broker topology follows the approved contracts: the first declared exchange wins,
// writers' routing keys are kept per event class, reader queues and binding keys default to the
// channel, consumer groups are listed once, the largest partition count wins, fanout bindings carry
// no key, an Avro writer's codec is registered once per class and non-event channels are ignored.
func TestChannelTopologyFromContracts(t *testing.T) {
	avro := json.RawMessage(orderAvro)
	inv := &inventory.Inventory{Usage: []inventory.VersionUsage{
		usage("billing", "new", inventory.ChannelUse{Channel: "orders", Kind: "queue", Reads: []string{"Order.v1"}, Exchange: &releases.ExchangeDecl{Name: "ev", Type: "topic"},
			ConsumerGroup: "billing", Queue: "billing-q", BindingKey: "order.*", Partitions: 3},
			inventory.ChannelUse{Channel: "audit", Kind: "queue", Reads: []string{"Audit.v1"}, Exchange: &releases.ExchangeDecl{Name: "audit-x", Type: "fanout"}, BindingKey: "ignored"},
			inventory.ChannelUse{Channel: "/orders", Kind: "http"}),
		usage("billing", "old", inventory.ChannelUse{Channel: "orders", Kind: "queue", Reads: []string{"Order.v1", "Order.v2"}, Exchange: &releases.ExchangeDecl{Name: "other", Type: "direct"},
			ConsumerGroup: "billing", Partitions: 1}),
		usage("orders", "new", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "Order.v2", RoutingKey: "order.v2", Encoding: "avro", AvroSchema: avro, Partitions: 2}),
		usage("orders", "old", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "Order.v1", RoutingKey: "order.v1", Encoding: "avro", AvroSchema: avro}),
		usage("shipping", "new", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "Order.v2", Encoding: "avro", AvroSchema: avro}),
	}}
	top := newChannelTopology(inv, nil)
	r := top.routes["orders"]
	if r.Exchange != "ev" || r.ExchangeType != "topic" || r.Partitions != 3 {
		t.Fatalf("orders exchange %+v", r)
	}
	if !reflect.DeepEqual(r.RoutingKeys, map[string]string{"Order.v1": "order.v1", "Order.v2": "order.v2"}) || !reflect.DeepEqual(r.Groups, []string{"billing"}) {
		t.Fatalf("routing keys %v groups %v", r.RoutingKeys, r.Groups)
	}
	if !reflect.DeepEqual(r.Bindings, []lab.Binding{{Queue: "billing-q", Key: "order.*"}, {Queue: "orders", Key: "orders"}}) {
		t.Fatalf("bindings %+v", r.Bindings)
	}
	if a := top.routes["audit"]; a.ExchangeType != "fanout" || len(a.Bindings) != 1 || a.Bindings[0].Key != "" || a.Bindings[0].Queue != "audit" {
		t.Fatalf("fanout bindings %+v", a)
	}
	if _, ok := top.routes["/orders"]; ok || len(top.problems) != 0 {
		t.Fatalf("http channel routed or problems %v", top.problems)
	}
	for _, class := range []string{"Order.v1", "Order.v2"} {
		if _, ok := top.codecs.Avro("orders", class); !ok {
			t.Fatalf("no avro codec for %s", class)
		}
	}
	if len(top.readers["orders"]) != 2 {
		t.Fatalf("readers %+v", top.readers["orders"])
	}
	if empty := newChannelTopology(nil, nil); empty.routes == nil || empty.codecs == nil || len(empty.routes) != 0 {
		t.Fatalf("topology without inventory %+v", empty)
	}
	if m := newEventModel(nil); m.writers == nil || len(m.writers) != 0 {
		t.Fatalf("event model without inventory %+v", m)
	}
	if !contains([]string{"a", "b"}, "b") || contains([]string{"a"}, "c") {
		t.Fatal("contains")
	}
}

// RL-FR-16: only queue channels have writers and duplicates; cache channels never produce events.
func TestEventModelIgnoresCacheChannels(t *testing.T) {
	m := newEventModel(cacheInv())
	if len(m.writers) != 0 || len(m.duplicates) != 0 {
		t.Fatalf("cache channels in the event model: %+v", m)
	}
	// A publish whose class is not among the workload's classes is gated by producer activity too.
	ev := newEventModel(eventInventory())
	reqs := publishReqs("OrderCreated.v2")
	prod, _ := ev.shapeEvents(reqs, nil, map[string][]string{"orders": {"old"}}, nil)
	if reqs[0].Kind != "skip" || prod["OrderCreated.v2"] {
		t.Fatalf("unlisted class: %+v %v", reqs, prod)
	}
}

// RL-FR-17: a seed value JSON cannot encode is rendered as text, never dropped.
func TestSeedValueFallsBackToText(t *testing.T) {
	if v := seedValue(math.Inf(1)); v != "+Inf" {
		t.Fatalf("seed %q", v)
	}
	if v := seedValue(map[string]any{"b": 1, "a": "x"}); v != `{"a":"x","b":1}` {
		t.Fatalf("seed %q", v)
	}
}

// RL-FR-16: out-of-order delivery swaps pairs only; a single event on a channel is never reordered
// and its channel is not reported; a reordered window is recorded as an event.
func TestReorderPairsOnly(t *testing.T) {
	reqs := []workload.Request{{Seq: 0, Kind: "publish", Channel: "orders"}}
	if chs := reorder(reqs, map[string]bool{"orders": true}); len(chs) != 0 || reqs[0].Reordered {
		t.Fatalf("single event reordered: %v %+v", chs, reqs)
	}
	s := &session{env: &Env{}, trace: &Trace{}, topo: channelTopology{outOfOrder: map[string]bool{"orders": true}}}
	out := s.shapeWindow(3, "mixed", []workload.Request{{Seq: 0, Kind: "publish", Channel: "orders"}, {Seq: 1, Kind: "publish", Channel: "orders"}}, nil)
	ev := eventsOf(s.trace, "events.reordered")
	if len(out) != 2 || out[0].Seq != 1 || !out[0].Reordered || len(ev) != 1 || ev[0].Step != 3 || !strings.HasSuffix(ev[0].Detail, "on orders") {
		t.Fatalf("reordered %+v events %+v", out, ev)
	}
}

// RL-FR-16: corpora named by contracts are read once per file; a missing corpus file fails the
// environment; without a registry or inventory there is nothing to read.
func TestLoadCorpora(t *testing.T) {
	if out, err := loadCorpora(nil, nil); err != nil || len(out) != 0 {
		t.Fatalf("nil inputs: %v %v", out, err)
	}
	reg := &releases.Registry{Files: map[string]releases.File{"corpora/old.jsonl": {Path: "corpora/old.jsonl", Data: []byte("{\"id\": 1}\n{\"id\": 2}\n")}}}
	inv := &inventory.Inventory{Usage: []inventory.VersionUsage{
		usage("orders", "old", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "Order.v1", Corpus: "corpora/old.jsonl"}),
		usage("orders", "new", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "Order.v1", Corpus: "corpora/old.jsonl"}, inventory.ChannelUse{Channel: "x", Kind: "queue"}),
	}}
	out, err := loadCorpora(reg, inv)
	if err != nil || len(out) != 1 || len(out["corpora/old.jsonl"]) != 2 {
		t.Fatalf("corpora %v %v", out, err)
	}
	inv.Usage = append(inv.Usage, usage("orders", "new", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "Order.v2", Corpus: "corpora/missing.jsonl"}))
	if _, err := loadCorpora(reg, inv); err == nil || !strings.Contains(err.Error(), "corpus corpora/missing.jsonl") {
		t.Fatalf("missing corpus: %v", err)
	}
}

// RL-FR-11, RL-FR-16: NewEnv fails on unpinned images and unreadable corpora, honours the workload's
// fixture row count and its row limit, and leaves baseline and fixture empty when the project
// declares a database without them.
func TestNewEnvFailuresAndFixtureRows(t *testing.T) {
	build := func(edit func(dir string)) EnvInput {
		dir := rehearsaltest.WarehouseDir(t, edit)
		reg, err := releases.LoadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		spec := reg.Releases["release.yaml"]
		inv, err := inventory.Build(reg, spec, inventory.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: &rehearsaltest.Runtime{}, Images: rehearsaltest.Images(reg), LeaseSeconds: 600}
	}
	in := build(nil)
	unpinned := in
	unpinned.Images = map[string]string{}
	if _, _, _, err := NewEnv(unpinned); domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "not pinned") {
		t.Fatalf("unpinned images: %v", err)
	}
	corpus := in
	inv := *in.Inventory
	inv.Usage = append(append([]inventory.VersionUsage(nil), inv.Usage...), usage("api", "new", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "Order.v1", Corpus: "corpora/none.jsonl"}))
	corpus.Inventory = &inv
	if _, _, _, err := NewEnv(corpus); err == nil || !strings.Contains(err.Error(), "corpus corpora/none.jsonl") {
		t.Fatalf("unreadable corpus: %v", err)
	}

	addFixture := func(rows string) func(dir string) {
		return func(dir string) {
			p := filepath.Join(dir, "workloads", "warehouse-flow-v1.yaml")
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, append(b, []byte("fixture: {rows: "+rows+"}\n")...), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	base, _, _, err := NewEnv(in)
	if err != nil {
		t.Fatal(err)
	}
	few, _, _, err := NewEnv(build(addFixture("2")))
	if err != nil {
		t.Fatal(err)
	}
	if few.FixtureSQL == "" || few.FixtureSQL == base.FixtureSQL || len(few.FixtureSQL) >= len(base.FixtureSQL) {
		t.Fatalf("fixture rows not honoured: %d vs %d bytes", len(few.FixtureSQL), len(base.FixtureSQL))
	}
	if _, _, _, err := NewEnv(build(addFixture("300000"))); domain.CodeOf(err) != domain.CodeResourceLimit {
		t.Fatalf("fixture over the row limit: %v", err)
	}

	bare := build(nil)
	db := *bare.Registry.Project.Database
	db.Baseline, db.FixtureProfile = "", ""
	bare.Registry.Project.Database = &db
	env, _, _, err := NewEnv(bare)
	if err != nil || env.Baseline != "" || env.FixtureSQL != "" {
		t.Fatalf("database without baseline and fixture: %v %q", err, env.Baseline)
	}
}

// RL-FR-16, RL-FR-35: engine lookup and pinned volumes tolerate a missing registry.
func TestManifestHelpers(t *testing.T) {
	m := lab.Manifest{Containers: []lab.ContainerDecl{{Name: "mq", Engine: lab.EngineRabbitMQ, ImageRef: "x", Image: "sha256:1"}}}
	if !hasEngine(m, lab.EngineRabbitMQ) || hasEngine(m, lab.EngineKafka) {
		t.Fatal("hasEngine")
	}
	attachPinnedVolumes(&m, nil)
	if m.Containers[0].ImageVolumesPinned {
		t.Fatal("volumes attached without a registry")
	}
	_ = context.Background
}
