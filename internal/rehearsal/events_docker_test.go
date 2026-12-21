package rehearsal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// RL-FR-16, RL-FR-17, RL-T-15, RL-T-16: a warehouse rehearsal with a real Kafka broker and a real
// Memcached cache. Avro events of the old api's class are produced while it is active (out of order:
// the contracts allow it), the old-format corpus is replayed once the new api version (a declared
// reader) is active, and old-shape cache entries and flags are written under the contracts' key
// conventions. Nothing consumes the topic here, so queueLag fails with per-partition evidence.
func TestDockerRehearsalKafkaAvroCorpus(t *testing.T) {
	env := warehouseEnv(t, "release.yaml")
	rt := env.Runtime.(*lab.DockerRuntime)
	if rt.Self == "" {
		t.Skip("must run inside a container attached to lab networks")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	kf, err := rt.C.ImageInspect(ctx, "apache/kafka:3.9.0")
	if err != nil {
		t.Skip("kafka image not present: ", err)
	}
	mc, err := rt.C.ImageInspect(ctx, "memcached:1.6-alpine")
	if err != nil {
		t.Skip("memcached image not present: ", err)
	}
	defer func(a time.Duration) { settleTimeout = a }(settleTimeout)
	settleTimeout = 2 * time.Second

	kafkaInv := &inventory.Inventory{Infrastructure: []inventory.TopoService{{Name: "kafka", Role: "broker", Image: "apache/kafka:3.9.0"}, {Name: "cache", Role: "cache", Image: "memcached:1.6-alpine"}}}
	m, _, err := lab.Build("tmpl", "p", kafkaInv, map[string]string{"apache/kafka:3.9.0": kf.ID, "memcached:1.6-alpine": mc.ID}, 600)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Containers {
		if c.Engine == lab.EngineKafka || c.Engine == lab.EngineMemcached {
			env.Manifest.Containers = append(env.Manifest.Containers, c)
		}
	}
	schema := json.RawMessage(`{"type": "record", "name": "OrderCreated", "fields": [{"name": "id", "type": "long"}, {"name": "sku", "type": "string"}]}`)
	env.Inventory.Usage = append(env.Inventory.Usage,
		inventory.VersionUsage{Service: "api", Version: "new", Channels: []inventory.ChannelUse{
			{Channel: "orders", Kind: "queue", Reads: []string{"OrderCreated.v1"}, ConsumerGroup: "api", OutOfOrderAllowed: true}}},
		inventory.VersionUsage{Service: "api", Version: "old", Channels: []inventory.ChannelUse{
			{Channel: "orders", Kind: "queue", Writes: "OrderCreated.v1", Encoding: "avro", AvroSchema: schema, Partitions: 2, KeyField: "id",
				OutOfOrderAllowed: true, Corpus: "events/v1.jsonl"},
			{Channel: "catalog", Kind: "cache", Writes: "Catalog.v1", KeyPattern: "catalog:{sku}", Seed: []releases.CacheSeed{{Key: "sku-1", Value: map[string]any{"name": "Widget"}}}},
			{Channel: "settings", Kind: "cache", Flags: true, KeyPattern: "cfg:flag:{name}"}}})
	env.Corpora = map[string][]map[string]any{"events/v1.jsonl": {{"id": json.Number("1"), "sku": "old-1"}, {"id": json.Number("2"), "sku": "old-2"}}}
	env.Workload.Actors = append(env.Workload.Actors, releases.WorkloadActor{ID: "producer", Target: "orders", Actions: []releases.WorkloadAction{{
		ID: "order-created", Kind: "publish", Channel: "orders", EventClass: "OrderCreated.v1",
		Payload: map[string]string{"id": "$int:900000|999999", "sku": "$pick:sku-1|sku-2"},
	}}})
	env.Invariants = append(env.Invariants, releases.Invariant{ID: "no-event-lag", Expect: map[string]map[string]any{"queueLag": {"max": float64(0)}}})

	tr := env.Run(ctx, []string{"migrate:expand_orders", "deploy:api", "flag:new-shipping=on", "invalidate:catalog"}, RunOptions{LabID: labID("t-kafka-")})
	if tr.InfraError != "" {
		t.Fatalf("infra: %s", tr.InfraError)
	}
	kinds := map[string]int{}
	for _, e := range tr.Events {
		kinds[e.Kind]++
	}
	for _, k := range []string{"events.channel", "events.settled", "events.reordered", "events.corpus", "cache.seeded", "cache.invalidated", "flag.toggled"} {
		if kinds[k] == 0 {
			t.Fatalf("missing %s event: %v", k, kinds)
		}
	}
	corpus, avro := 0, 0
	for _, o := range tr.Outcomes {
		if o.Kind != "publish" {
			continue
		}
		if o.Class != workload.OK {
			t.Fatalf("publish outcome %+v", o)
		}
		avro++
		if o.Corpus {
			corpus++
		}
	}
	if corpus != 2 || avro <= corpus {
		t.Fatalf("published %d events, %d from the corpus", avro, corpus)
	}
	partitions := false
	for _, c := range tr.Checkpoints {
		for _, r := range c.Results {
			if r.Invariant == "no-event-lag" && r.Observed["partitions"] != nil && strings.Contains(r.Detail, "orders=") {
				partitions = true
			}
		}
	}
	if !partitions {
		t.Fatal("queueLag must report per-partition pending events")
	}
	if len(tr.Unsupported) != 0 {
		t.Fatalf("unsupported: %v", tr.Unsupported)
	}
}
