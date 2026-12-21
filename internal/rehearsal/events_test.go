package rehearsal

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

func usage(svc, ver string, chs ...inventory.ChannelUse) inventory.VersionUsage {
	return inventory.VersionUsage{Service: svc, Version: ver, Channels: chs}
}

func publishes(channel string, n int) []workload.Request {
	var out []workload.Request
	for i := 0; i < n; i++ {
		out = append(out, workload.Request{Seq: i, Kind: "publish", Channel: channel, EventClass: "E.v1"})
	}
	return out
}

// RL-FR-16: out-of-order delivery is injected only on channels whose contracts all allow it, by
// swapping adjacent events deterministically; other channels and corpus replays keep their order.
func TestOutOfOrderOnlyWhereAllowed(t *testing.T) {
	inv := &inventory.Inventory{Usage: []inventory.VersionUsage{
		usage("orders", "old", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "E.v1", OutOfOrderAllowed: true},
			inventory.ChannelUse{Channel: "payments", Kind: "queue", Writes: "P.v1", OutOfOrderAllowed: true}),
		usage("billing", "old", inventory.ChannelUse{Channel: "orders", Kind: "queue", Reads: []string{"E.v1"}, OutOfOrderAllowed: true},
			inventory.ChannelUse{Channel: "payments", Kind: "queue", Reads: []string{"P.v1"}}),
	}}
	topo := newChannelTopology(inv, nil)
	if !topo.outOfOrder["orders"] || topo.outOfOrder["payments"] {
		t.Fatalf("out-of-order channels %v", topo.outOfOrder)
	}
	reqs := append(publishes("orders", 5), publishes("payments", 2)...)
	reqs = append(reqs, workload.Request{Seq: 99, Kind: "publish", Channel: "orders", Corpus: true}, workload.Request{Seq: 100, Kind: "http"})
	again := append([]workload.Request(nil), reqs...)
	chs := reorder(reqs, topo.outOfOrder)
	if !reflect.DeepEqual(chs, []string{"orders"}) {
		t.Fatalf("reordered channels %v", chs)
	}
	var seqs []int
	for _, q := range reqs[:5] {
		seqs = append(seqs, q.Seq)
	}
	if !reflect.DeepEqual(seqs, []int{1, 0, 3, 2, 4}) || !reqs[0].Reordered || reqs[4].Reordered {
		t.Fatalf("orders delivery %v", reqs[:5])
	}
	if reqs[5].Seq != 0 || reqs[6].Seq != 1 || reqs[5].Reordered || reqs[7].Reordered || reqs[7].Seq != 99 {
		t.Fatalf("payments and corpus must keep their order: %v", reqs[5:])
	}
	reorder(again, topo.outOfOrder)
	if !reflect.DeepEqual(again, reqs) {
		t.Fatal("reordering must be deterministic")
	}
	if len(reorder(publishes("other", 3), topo.outOfOrder)) != 0 {
		t.Fatal("channels without contracts are never reordered")
	}
}

func corpusInv() *inventory.Inventory {
	return &inventory.Inventory{Usage: []inventory.VersionUsage{
		usage("orders", "old", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "OrderCreated.v1", Corpus: "events/v1.jsonl"}),
		usage("billing", "old", inventory.ChannelUse{Channel: "orders", Kind: "queue", Reads: []string{"OrderCreated.v1"}}),
		usage("billing", "new", inventory.ChannelUse{Channel: "orders", Kind: "queue", Reads: []string{"OrderCreated.v1", "OrderCreated.v2"}}),
	}}
}

// RL-FR-16: an old-format corpus is replayed once, in the first window in which a new reader of its
// channel is active, as publish events of the writer's class without ledger acks.
func TestCorpusReplayedToNewConsumers(t *testing.T) {
	corpora := map[string][]map[string]any{"events/v1.jsonl": {{"id": json.Number("1"), "status": "NEW"}, {"id": json.Number("2"), "status": "NEW"}}}
	topo := newChannelTopology(corpusInv(), corpora)
	if len(topo.corpora) != 1 || len(topo.problems) != 0 {
		t.Fatalf("corpora %+v problems %v", topo.corpora, topo.problems)
	}
	s := &session{env: &Env{}, trace: &Trace{}, topo: topo}
	base := publishes("orders", 2)
	if out := s.shapeWindow(1, workload.PhaseBaseline, append([]workload.Request(nil), base...), map[string][]string{"billing": {"old"}}); len(out) != 2 {
		t.Fatalf("no new consumer yet, no replay: %d", len(out))
	}
	out := s.shapeWindow(2, workload.PhaseMixed, append([]workload.Request(nil), base...), map[string][]string{"billing": {"old", "new"}})
	if len(out) != 4 {
		t.Fatalf("replay missing: %+v", out)
	}
	for i, q := range out[2:] {
		if !q.Corpus || q.Kind != "publish" || q.Channel != "orders" || q.EventClass != "OrderCreated.v1" || q.Seq != corpusBase+i || q.Step != 2 || q.Body["id"] != corpora["events/v1.jsonl"][i]["id"] {
			t.Fatalf("corpus request %+v", q)
		}
	}
	if out := s.shapeWindow(3, workload.PhaseFinal, append([]workload.Request(nil), base...), map[string][]string{"billing": {"new"}}); len(out) != 2 {
		t.Fatalf("a corpus is replayed once: %d", len(out))
	}
	found := false
	for _, e := range s.trace.Events {
		if e.Kind == "events.corpus" && e.Step == 2 && strings.Contains(e.Detail, "events/v1.jsonl") {
			found = true
		}
	}
	if !found || len(s.unreplayedCorpora()) != 0 {
		t.Fatalf("events %+v", s.trace.Events)
	}
}

// RL-FR-16: a declared corpus that a completed run never replayed, a corpus that was not loaded and
// an encoding the lab cannot build are UNSUPPORTED, never a pass.
func TestCorpusNeverReplayedIsUnsupported(t *testing.T) {
	topo := newChannelTopology(corpusInv(), map[string][]map[string]any{"events/v1.jsonl": {{"id": "1"}}})
	s := &session{env: &Env{}, trace: &Trace{}, topo: topo}
	s.shapeWindow(1, workload.PhaseBaseline, nil, map[string][]string{"billing": {"old"}})
	if un := s.unreplayedCorpora(); len(un) != 1 || !strings.Contains(un[0], "never replayed") {
		t.Fatalf("unreplayed %v", un)
	}
	if p := newChannelTopology(corpusInv(), nil).problems; len(p) != 1 || !strings.Contains(p[0], "not loaded") {
		t.Fatalf("missing corpus %v", p)
	}
	broken := &inventory.Inventory{Usage: []inventory.VersionUsage{usage("orders", "new", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "OrderCreated.v2",
		Encoding: "avro", AvroSchema: json.RawMessage(`{"type": "record", "name": "R", "fields": [{"name": "a", "type": {"type": "array", "items": "int"}}]}`)})}}
	bt := newChannelTopology(broken, nil)
	if len(bt.problems) != 1 {
		t.Fatalf("unusable Avro schema must be reported: %v", bt.problems)
	}
	if _, err := bt.codecs.Encode("orders", "OrderCreated.v2", map[string]any{"a": "1"}); err == nil {
		t.Fatal("an unusable encoding must refuse events")
	}
	ok := &inventory.Inventory{Usage: []inventory.VersionUsage{usage("orders", "new", inventory.ChannelUse{Channel: "orders", Kind: "queue", Writes: "OrderCreated.v2",
		Encoding: "avro", KeyField: "id", AvroSchema: json.RawMessage(`{"type": "record", "name": "R", "fields": [{"name": "id", "type": "long"}]}`)})}}
	enc, err := newChannelTopology(ok, nil).codecs.Encode("orders", "OrderCreated.v2", map[string]any{"id": "5"})
	if err != nil || enc.ContentType != workload.ContentAvro || enc.Key != "5" {
		t.Fatalf("avro codec from the contract: %+v %v", enc, err)
	}
}

// fakeCache records cache operations.
type fakeCache struct {
	set     map[string]string
	matches [][]lab.KeyMatch
}

func (f *fakeCache) Engine() string { return lab.EngineMemcached }
func (f *fakeCache) Set(_ context.Context, k, v string) error {
	if f.set == nil {
		f.set = map[string]string{}
	}
	f.set[k] = v
	return nil
}
func (f *fakeCache) Get(_ context.Context, k string) (string, bool, error) {
	v, ok := f.set[k]
	return v, ok, nil
}
func (f *fakeCache) InvalidateMatching(_ context.Context, m []lab.KeyMatch) (int, error) {
	f.matches = append(f.matches, m)
	return 2, nil
}

func cacheInv() *inventory.Inventory {
	return &inventory.Inventory{Usage: []inventory.VersionUsage{
		usage("api", "old", inventory.ChannelUse{Channel: "catalog", Kind: "cache", Writes: "Catalog.v1", KeyPattern: "catalog:{sku}",
			Seed: []releases.CacheSeed{{Key: "sku-1", Value: map[string]any{"name": "Widget", "price": "10"}}, {Key: "sku-2", Value: "legacy"}}},
			inventory.ChannelUse{Channel: "settings", Kind: "cache", Flags: true, KeyPattern: "cfg:flag:{name}"}),
		usage("api", "new", inventory.ChannelUse{Channel: "catalog", Kind: "cache", Writes: "Catalog.v2", KeyPattern: "catalog:{sku}",
			Seed: []releases.CacheSeed{{Key: "sku-9", Value: "new-shape"}}}),
	}}
}

// RL-FR-17: the lab writes the old-shape entries of old-version cache contracts under their key
// convention before the old revision starts; new-version seeds are not written; without a cache
// the seeds are UNSUPPORTED.
func TestCacheSeedFromOldContracts(t *testing.T) {
	fc := &fakeCache{}
	s := &session{env: &Env{}, trace: &Trace{}, topo: newChannelTopology(cacheInv(), nil), cache: fc}
	if err := s.seedCache(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"catalog:sku-1": `{"name":"Widget","price":"10"}`, "catalog:sku-2": "legacy"}
	if !reflect.DeepEqual(fc.set, want) {
		t.Fatalf("seeded %v, want %v", fc.set, want)
	}
	if len(s.trace.Events) != 1 || s.trace.Events[0].Kind != "cache.seeded" || !strings.Contains(s.trace.Events[0].Detail, "2 old-shape entries") {
		t.Fatalf("events %+v", s.trace.Events)
	}
	s2 := &session{env: &Env{}, trace: &Trace{}, topo: newChannelTopology(cacheInv(), nil)}
	if err := s2.seedCache(context.Background()); err != nil || len(s2.trace.Unsupported) != 1 {
		t.Fatalf("seeds without a cache: %v %v", err, s2.trace.Unsupported)
	}
}

// RL-FR-17: flags are mirrored under the key convention of cache contracts that declare flags; no
// key is assumed when none does; flag contracts without a cache are UNSUPPORTED.
func TestFlagKeyFromContract(t *testing.T) {
	fc := &fakeCache{}
	s := &session{env: &Env{}, trace: &Trace{}, topo: newChannelTopology(cacheInv(), nil), cache: fc}
	if err := s.mirrorFlag(context.Background(), "new-shipping", true); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fc.set, map[string]string{"cfg:flag:new-shipping": "1"}) {
		t.Fatalf("flag keys %v", fc.set)
	}
	none := &fakeCache{}
	s2 := &session{env: &Env{}, trace: &Trace{}, topo: newChannelTopology(&inventory.Inventory{}, nil), cache: none}
	if err := s2.mirrorFlag(context.Background(), "new-shipping", true); err != nil || len(none.set) != 0 {
		t.Fatalf("no flag contract, no assumed key: %v %v", none.set, err)
	}
	s3 := &session{env: &Env{}, trace: &Trace{}, topo: newChannelTopology(cacheInv(), nil)}
	_ = s3.mirrorFlag(context.Background(), "a", true)
	_ = s3.mirrorFlag(context.Background(), "b", false)
	if len(s3.trace.Unsupported) != 1 {
		t.Fatalf("flags without a cache: %v", s3.trace.Unsupported)
	}
}

// RL-FR-17, RL-T-16: invalidation deletes the keys of the contract's key pattern (default: the
// channel key and "<channel>:*") and records the pattern in the invalidation phase.
func TestInvalidateUsesContractKeyPattern(t *testing.T) {
	fc := &fakeCache{}
	s := &session{env: &Env{}, trace: &Trace{}, topo: newChannelTopology(cacheInv(), nil), cache: fc}
	ctx := context.Background()
	if err := s.invalidate(ctx, 1, "catalog"); err != nil {
		t.Fatal(err)
	}
	if err := s.invalidate(ctx, 2, "sessions"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fc.matches[0], lab.KeyMatches("catalog", "catalog:{sku}")) || !reflect.DeepEqual(fc.matches[1], lab.KeyMatches("sessions", "")) {
		t.Fatalf("matches %+v", fc.matches)
	}
	if !strings.Contains(s.trace.Events[0].Detail, "catalog:{sku}") || !strings.Contains(s.trace.Events[1].Detail, "sessions:") {
		t.Fatalf("events %+v", s.trace.Events)
	}
}

// RL-FR-16: the compose-pg-kafka profile promises a Kafka broker; a topology without an apache/kafka
// broker yields an UNKNOWN lab note (blocks TESTED_PASS).
func TestKafkaProfileWithoutBrokerIsUnknown(t *testing.T) {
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
	spec.Runtime = "compose-pg-kafka"
	_, _, notes, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Images: imgs, LeaseSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	if un := lab.Unmodeled(notes); len(un) != 1 || !strings.Contains(un[0], "no apache/kafka broker") {
		t.Fatalf("notes %v", un)
	}
}
