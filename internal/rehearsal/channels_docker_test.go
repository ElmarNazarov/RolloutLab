package rehearsal

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// RL-FR-16, RL-FR-17, RL-FR-19, RL-T-15, RL-T-16: a rehearsal of the warehouse release in a lab that
// also runs a RabbitMQ broker and a Redis cache. Events are published to a real queue (duplicates
// where the contract allows them) while real replicas serve traffic; nothing consumes them here, so
// their effects are pending (ackedPresent INCONCLUSIVE, never FAIL), queueLag observes the pending
// events and FAILs, and drain:<channel> is an observed failure. Flags are mirrored to the cache,
// invalidation is recorded, and stall/timeout faults are injected during step windows and healed.
func TestDockerRehearsalEventsCacheAndFaults(t *testing.T) {
	env := warehouseEnv(t, "release.yaml")
	rt := env.Runtime.(*lab.DockerRuntime)
	if rt.Self == "" {
		t.Skip("must run inside a container attached to lab networks")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	mq, err := rt.C.ImageInspect(ctx, "rabbitmq:4.0-alpine")
	if err != nil {
		t.Skip("rabbitmq image not present: ", err)
	}
	rd, err := rt.C.ImageInspect(ctx, "redis:7.4-alpine")
	if err != nil {
		t.Skip("redis image not present: ", err)
	}
	defer func(a, b time.Duration) { settleTimeout, drainTimeout = a, b }(settleTimeout, drainTimeout)
	settleTimeout, drainTimeout = 2*time.Second, 3*time.Second

	env.Manifest.Containers = append(env.Manifest.Containers,
		lab.ContainerDecl{Name: "queue", Image: mq.ID, Role: "broker", Port: 5672, MemoryMB: 1024, Engine: lab.EngineRabbitMQ, Env: map[string]string{
			"RABBITMQ_DEFAULT_USER": lab.DBUser, "RABBITMQ_DEFAULT_PASS": lab.LabSecretValue,
			"RABBITMQ_ENABLED_PLUGINS_FILE": "/var/lib/rabbitmq/enabled_plugins", "RABBITMQ_ENABLED_PLUGINS": "rabbitmq_management"}},
		lab.ContainerDecl{Name: "redis", Image: rd.ID, Role: "cache", Port: 6379, MemoryMB: 256, Engine: lab.EngineRedis})
	env.Inventory.Usage = append(env.Inventory.Usage, inventory.VersionUsage{Service: "billing", Version: "old",
		Channels: []inventory.ChannelUse{{Channel: "orders.created", Kind: "queue", Reads: []string{"OrderCreated.v1"}, DuplicatesAllowed: true}}})
	env.Workload.Actors = append(env.Workload.Actors, releases.WorkloadActor{ID: "producer", Target: "orders", Actions: []releases.WorkloadAction{{
		ID: "order-created", Kind: "publish", Channel: "orders.created", EventClass: "OrderCreated.v1",
		Payload: map[string]string{"id": "$int:900000|999999", "sku": "$pick:sku-1|sku-2"},
		Ack:     &releases.WorkloadAck{IDField: "id", Table: "orders", Fields: []string{"sku"}},
	}}})
	env.Workload.Faults = []releases.FaultSpec{
		{ID: "stall-api", Kind: "stall", Target: "api", AtStep: 2, DurationMs: 1500},
		{ID: "cut-cache", Kind: "timeout", Target: "redis", AtStep: 3, DurationMs: 1500},
	}
	env.Invariants = append(env.Invariants,
		releases.Invariant{ID: "event-effects", Expect: map[string]map[string]any{"ackedPresent": {"table": "orders", "key": "id"}}},
		releases.Invariant{ID: "no-event-lag", Expect: map[string]map[string]any{"queueLag": {"max": float64(0)}}})

	actions := []string{"migrate:expand_orders", "deploy:api", "flag:new-shipping=on", "invalidate:catalog", "drain:orders.created"}
	tr := env.Run(ctx, actions, RunOptions{LabID: labID("t-ev-")})
	if tr.InfraError != "" {
		t.Fatalf("infra: %s", tr.InfraError)
	}
	if !strings.Contains(tr.Failure, "orders.created not drained") {
		t.Fatalf("drain of an unconsumed channel must be an observed failure: %q", tr.Failure)
	}
	if st := tr.Status(); st != oracle.Fail {
		t.Fatalf("status %s", st)
	}
	kinds := map[string]int{}
	for _, e := range tr.Events {
		kinds[e.Kind]++
	}
	for _, k := range []string{"events.channel", "events.settled", "flag.toggled", "cache.invalidated", "fault.injected", "fault.healed"} {
		if kinds[k] == 0 {
			t.Fatalf("missing %s event: %v", k, kinds)
		}
	}
	if kinds["fault.injected"] != 2 || kinds["fault.healed"] != 2 {
		t.Fatalf("faults: %v", kinds)
	}
	published, dups := 0, 0
	for _, o := range tr.Outcomes {
		if o.Kind == "publish" {
			if o.Class != workload.OK {
				t.Fatalf("publish outcome %+v", o)
			}
			published++
			if o.Duplicate {
				dups++
			}
		}
	}
	if published == 0 || dups == 0 {
		t.Fatalf("published %d, duplicates %d", published, dups)
	}
	lagFailed := false
	for _, c := range tr.Checkpoints {
		for _, r := range c.Results {
			switch r.Invariant {
			case "no-event-lag":
				if r.Status == oracle.Fail {
					lagFailed = true
				}
				if r.Status == oracle.Pass {
					t.Fatalf("queue lag cannot pass with unconsumed events: %+v", r)
				}
			case "event-effects":
				if r.Status == oracle.Fail || r.Status == oracle.Pass {
					t.Fatalf("effects of pending events are neither lost nor present: %+v", r)
				}
			}
		}
	}
	if !lagFailed {
		t.Fatal("queueLag must observe the pending events")
	}
}
