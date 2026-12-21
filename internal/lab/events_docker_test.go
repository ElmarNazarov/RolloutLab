package lab

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/rolloutlab/rolloutlab/internal/workload"
)

func dockerEngineLab(t *testing.T, name string, decls ...func(ctx context.Context, rt *DockerRuntime) (ContainerDecl, bool)) (*DockerRuntime, *Lab, context.Context) {
	t.Helper()
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run")
	}
	rt, err := NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if rt.Self == "" {
		t.Skip("must run inside a container attached to lab networks")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	m := Manifest{APIVersion: ManifestVersion, LabID: UniqueLabID(name), Project: "test", LeaseSeconds: 300}
	m.Network.Internal = true
	for _, d := range decls {
		c, ok := d(ctx, rt)
		if !ok {
			t.Skip("engine image not present")
		}
		m.Containers = append(m.Containers, c)
	}
	l, err := rt.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Down(context.Background(), l) })
	return rt, l, ctx
}

func kafkaDecl(ctx context.Context, rt *DockerRuntime) (ContainerDecl, bool) {
	ii, err := rt.C.ImageInspect(ctx, "apache/kafka:3.9.0")
	if err != nil {
		return ContainerDecl{}, false
	}
	return ContainerDecl{Name: "kafka", Image: ii.ID, Role: "broker", Port: KafkaPort, MemoryMB: 1536, CPUs: 2, Engine: EngineKafka,
		Env: kafkaEnv("kafka"), Tmpfs: append([]string{"/tmp"}, kafkaWritable...)}, true
}

// RL-FR-16, RL-FR-11: a real single-node KRaft broker runs non-root on a read-only rootfs; events are
// produced with key and headers, lag is exact per partition for a declared consumer group, and the
// topic drains once the group commits.
func TestDockerKafkaBrokerLag(t *testing.T) {
	rt, l, ctx := dockerEngineLab(t, "lab-kafka", kafkaDecl)
	in := l.ByAlias("kafka")
	if r, err := rt.Exec(ctx, l, in, []string{"id", "-u"}, nil); err != nil || strings.TrimSpace(string(r.Stdout)) != "1000" {
		t.Fatalf("broker must run as uid 1000: %v %+v", err, r)
	}
	if r, err := rt.Exec(ctx, l, in, []string{"touch", "/opt/kafka/bin/x"}, nil); err == nil && r.ExitCode == 0 {
		t.Fatal("broker rootfs must be read-only")
	}
	k, err := NewKafka(l)
	if err != nil || k == nil {
		t.Fatalf("driver %v %v", k, err)
	}
	defer k.Close()
	k.SetRoutes(map[string]ChannelRoute{"orders": {Partitions: 3, Groups: []string{"billing"}}})
	created, err := k.Ensure(ctx, "orders")
	if err != nil || !created {
		t.Fatalf("ensure %v %v", created, err)
	}
	for i := 0; i < 6; i++ {
		ev := workload.Event{ID: "rl-1-" + string(rune('0'+i)), Class: "OrderCreated.v1", Body: []byte{0xC3, 0x01, byte(i)}, ContentType: workload.ContentAvro, Key: "k" + string(rune('0'+i)), Seq: i}
		if routed, err := k.Publish(ctx, "orders", ev); err != nil || !routed {
			t.Fatalf("publish %d: %v %v", i, routed, err)
		}
	}
	d := k.Depths(ctx, []string{"orders"})
	parts := k.Partitions()["orders"]
	sum := 0
	for _, p := range parts {
		sum += p
	}
	if d["orders"] != 6 || len(parts) != 3 || sum != 6 {
		t.Fatalf("depth %v partitions %v: %s", d, parts, k.DepthError())
	}
	cons, err := kgo.NewClient(kgo.SeedBrokers(k.addr), kgo.Dialer(pinnedDialer(k.addr)), kgo.ConsumerGroup("billing"), kgo.ConsumeTopics("orders"),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.DisableAutoCommit())
	if err != nil {
		t.Fatal(err)
	}
	defer cons.Close()
	got := 0
	for got < 6 && ctx.Err() == nil {
		fs := cons.PollFetches(ctx)
		fs.EachRecord(func(r *kgo.Record) {
			got++
			if !bytes.HasPrefix(r.Value, []byte{0xC3, 0x01}) || len(r.Headers) < 4 || r.Headers[1].Key != "x-rolloutlab-event-class" {
				t.Errorf("record %+v", r)
			}
		})
	}
	if err := cons.CommitUncommittedOffsets(ctx); err != nil {
		t.Fatal(err)
	}
	if _, drained := k.WaitDrained(ctx, []string{"orders"}, 20*time.Second); !drained {
		t.Fatalf("committed group must drain: %v", k.Depths(ctx, []string{"orders"}))
	}
}

// RL-FR-16: a real RabbitMQ broker gets a topic exchange with two bound reader queues and a fanout
// exchange; one publish lands in every bound queue and the channel depth is their sum.
func TestDockerRabbitExchanges(t *testing.T) {
	rt, l, ctx := dockerEngineLab(t, "lab-exchanges", func(ctx context.Context, rt *DockerRuntime) (ContainerDecl, bool) {
		ii, err := rt.C.ImageInspect(ctx, "rabbitmq:4.0-alpine")
		if err != nil {
			return ContainerDecl{}, false
		}
		return ContainerDecl{Name: "queue", Image: ii.ID, Role: "broker", Port: 5672, MemoryMB: 1024, Engine: EngineRabbitMQ, Env: map[string]string{
			"RABBITMQ_DEFAULT_USER": DBUser, "RABBITMQ_DEFAULT_PASS": LabSecretValue,
			"RABBITMQ_ENABLED_PLUGINS_FILE": "/var/lib/rabbitmq/enabled_plugins", "RABBITMQ_ENABLED_PLUGINS": "rabbitmq_management"}}, true
	})
	b := NewBroker(rt, l)
	b.SetRoutes(map[string]ChannelRoute{
		"orders": {Exchange: "orders-x", ExchangeType: "topic", RoutingKeys: map[string]string{"OrderCreated.v2": "orders.created.v2"},
			Bindings: []Binding{{Queue: "billing", Key: "orders.created.*"}, {Queue: "reporting", Key: "#"}}},
		"prices": {Exchange: "prices-x", ExchangeType: "fanout", Bindings: []Binding{{Queue: "shop-prices"}, {Queue: "search-prices"}}},
	})
	for _, ch := range []string{"orders", "prices"} {
		if _, err := b.Ensure(ctx, ch); err != nil {
			t.Fatal(err)
		}
	}
	if routed, err := b.Publish(ctx, "orders", workload.Event{ID: "a", Class: "OrderCreated.v2", Body: []byte{0xC3, 0x01, 0x02}, ContentType: workload.ContentAvro}); err != nil || !routed {
		t.Fatalf("topic publish %v %v", routed, err)
	}
	if routed, err := b.Publish(ctx, "prices", workload.Event{ID: "b", Class: "Price.v1", Body: []byte("{}")}); err != nil || !routed {
		t.Fatalf("fanout publish %v %v", routed, err)
	}
	if d := b.Depths(ctx, []string{"orders", "prices"}); d["orders"] != 2 || d["prices"] != 2 {
		t.Fatalf("depths %v", d)
	}
	msgs, err := b.Get(ctx, "billing", 5)
	if err != nil || len(msgs) != 1 || msgs[0].Class != "OrderCreated.v2" {
		t.Fatalf("billing %+v %v", msgs, err)
	}
}

// RL-FR-17: a real Memcached cache runs read-only; the lab stores, reads and invalidates keys of a
// contract key pattern.
func TestDockerMemcachedCache(t *testing.T) {
	_, l, ctx := dockerEngineLab(t, "lab-memcached", func(ctx context.Context, rt *DockerRuntime) (ContainerDecl, bool) {
		ii, err := rt.C.ImageInspect(ctx, "memcached:1.6-alpine")
		if err != nil {
			return ContainerDecl{}, false
		}
		return ContainerDecl{Name: "cache", Image: ii.ID, Role: "cache", Port: MemcachedPort, MemoryMB: 256, Engine: EngineMemcached}, true
	})
	m := NewMemcached(l)
	if m == nil {
		t.Fatal("no memcached driver")
	}
	for _, k := range []string{"catalog:1", "catalog:2", "other:1"} {
		if err := m.Set(ctx, k, `{"v":1}`); err != nil {
			t.Fatal(err)
		}
	}
	if v, ok, err := m.Get(ctx, "catalog:1"); err != nil || !ok || v != `{"v":1}` {
		t.Fatalf("get %q %v %v", v, ok, err)
	}
	if n, err := m.InvalidateMatching(ctx, KeyMatches("catalog", "catalog:{id}")); err != nil || n != 2 {
		t.Fatalf("invalidate %d %v", n, err)
	}
	if _, ok, _ := m.Get(ctx, "other:1"); !ok {
		t.Fatal("other keys survive")
	}
}
