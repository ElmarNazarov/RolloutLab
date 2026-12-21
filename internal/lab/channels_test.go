package lab

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// RL-FR-16, RL-FR-17: a RabbitMQ broker gets the management plugin (plugins file on the data tmpfs,
// the rootfs is read-only) and a Redis cache is driven by the lab; other broker or cache images are
// started but reported as UNKNOWN coverage, never as exercised.
func TestBuildDrivesBrokerAndCacheEngines(t *testing.T) {
	build := func(broker, cache string) (Manifest, []string) {
		inv := &inventory.Inventory{Infrastructure: []inventory.TopoService{
			{Name: "postgres", Role: "database", Image: "postgres:16-alpine"},
			{Name: "queue", Role: "broker", Image: broker},
			{Name: "redis", Role: "cache", Image: cache},
		}}
		imgs := map[string]string{"postgres:16-alpine": "postgres@" + fakeDigest, broker: "b@" + fakeDigest, cache: "c@" + fakeDigest}
		m, notes, err := Build("lab-ch", "p", inv, imgs, 600)
		if err != nil {
			t.Fatal(err)
		}
		return m, notes
	}
	m, notes := build("docker.io/library/rabbitmq:4.0-alpine", "redis:7.4-alpine")
	l := &Lab{Manifest: m}
	q, _ := l.Decl("queue")
	if q.Engine != EngineRabbitMQ || q.Env["RABBITMQ_ENABLED_PLUGINS"] != "rabbitmq_management" || !strings.HasPrefix(q.Env["RABBITMQ_ENABLED_PLUGINS_FILE"], "/var/lib/rabbitmq/") {
		t.Fatalf("broker decl %+v", q)
	}
	if r, _ := l.Decl("redis"); r.Engine != EngineRedis {
		t.Fatalf("cache decl %+v", r)
	}
	if len(Unmodeled(notes)) != 0 {
		t.Fatalf("driven engines must not be UNKNOWN: %v", notes)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest with engines must validate: %v", err)
	}
	m, notes = build("bitnami/kafka:3.7", "hazelcast/hazelcast:5.5")
	l = &Lab{Manifest: m}
	if q, _ := l.Decl("queue"); q.Engine != "" {
		t.Fatalf("kafka must not be driven as RabbitMQ: %+v", q)
	}
	un := strings.Join(Unmodeled(notes), "\n")
	if !strings.Contains(un, "broker queue") || !strings.Contains(un, "cache redis") {
		t.Fatalf("undriven broker/cache must be UNKNOWN notes: %v", notes)
	}
	for ref, want := range map[string]bool{"rabbitmq": true, "rabbitmq:4.0-alpine@sha256:ab": true, "registry:5000/mirror/rabbitmq:3": true, "rabbitmq-exporter:1": false, "myrabbitmq": false} {
		if imageIs(ref, "rabbitmq") != want {
			t.Fatalf("imageIs(%s)", ref)
		}
	}
	if engineReady(EngineRabbitMQ) == nil || engineReady(EngineRedis) == nil || engineReady("") != nil {
		t.Fatalf("engine readiness probes")
	}
}

// execRuntime answers Exec with canned output per first argv elements.
type execRuntime struct {
	Runtime
	out   map[string]string
	exit  int
	argvs [][]string
}

func (f *execRuntime) Exec(_ context.Context, _ *Lab, _ *Instance, argv []string, _ []byte) (*ExecResult, error) {
	f.argvs = append(f.argvs, argv)
	for k, v := range f.out {
		if strings.Contains(strings.Join(argv, " "), k) {
			return &ExecResult{ExitCode: f.exit, Stdout: []byte(v)}, nil
		}
	}
	return &ExecResult{ExitCode: f.exit}, nil
}

// RL-FR-16: queue depths are exact counts of ready plus unacknowledged events; an absent queue is
// 0 and an unreadable depth is -1 (never 0, so a broken probe never reads as drained).
func TestBrokerDepths(t *testing.T) {
	l := &Lab{Instances: map[string]*Instance{"rl-x-queue": {Name: "rl-x-queue", Engine: EngineRabbitMQ, Host: "rl-x-queue"}}}
	rt := &execRuntime{out: map[string]string{"list_queues": "orders.created\t2\t1\nother\t0\t0\n"}}
	b := NewBroker(rt, l)
	if b == nil {
		t.Fatal("broker not found")
	}
	got := b.Depths(context.Background(), []string{"orders.created", "other", "absent"})
	if got["orders.created"] != 3 || got["other"] != 0 || got["absent"] != 0 {
		t.Fatalf("depths %v", got)
	}
	rt.exit = 2
	if got := b.Depths(context.Background(), []string{"orders.created"}); got["orders.created"] != -1 {
		t.Fatalf("failed probe must be -1: %v", got)
	}
	if d, drained := b.WaitDrained(context.Background(), []string{"orders.created"}, time.Millisecond); drained || d["orders.created"] != -1 {
		t.Fatalf("unreadable depth is never drained: %v %v", d, drained)
	}
	if NewBroker(rt, &Lab{Instances: map[string]*Instance{}}) != nil || NewCache(rt, &Lab{Instances: map[string]*Instance{}}) != nil {
		t.Fatal("no engine, no driver")
	}
}

// RL-FR-17, RL-T-16: invalidation deletes the channel key and keys under "<channel>:" (glob
// metacharacters escaped), passing keys as separate argv elements.
func TestCacheInvalidateArgv(t *testing.T) {
	l := &Lab{Instances: map[string]*Instance{"rl-x-redis": {Name: "rl-x-redis", Engine: EngineRedis}}}
	rt := &execRuntime{out: map[string]string{"--scan": "cat*:1\ncat*:2\n", "EXISTS": "1", "DEL": "3"}}
	c := NewCache(rt, l)
	n, err := c.Invalidate(context.Background(), "cat*")
	if err != nil || n != 3 {
		t.Fatalf("invalidate %d %v", n, err)
	}
	var scan, del []string
	for _, a := range rt.argvs {
		switch {
		case strings.Contains(strings.Join(a, " "), "--scan"):
			scan = a
		case strings.Contains(strings.Join(a, " "), "DEL"):
			del = a
		}
	}
	if scan[len(scan)-1] != `cat\*:*` {
		t.Fatalf("scan pattern %v", scan)
	}
	if strings.Join(del[3:], ",") != "DEL,cat*:1,cat*:2,cat*" {
		t.Fatalf("del argv %v", del)
	}
}

// RL-FR-16, RL-FR-17, RL-FR-19, RL-T-15, RL-T-16: a real RabbitMQ broker and Redis cache run in the
// lab with read-only rootfs; events are delivered (also twice with one message id), stay pending
// until consumed and are counted exactly; unrouted events are reported; cache flags and
// invalidation work; a partition cuts the cache off from its peers and heals with its alias; a
// freeze stalls it until thawed. Requires ROLLOUTLAB_TEST_DOCKER=1, a Docker socket and running
// inside a container (the worker attaches itself to the lab network).
func TestDockerBrokerCacheAndNetworkFaults(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	mq, err := rt.C.ImageInspect(ctx, "rabbitmq:4.0-alpine")
	if err != nil {
		t.Skip("rabbitmq image not present: ", err)
	}
	rd, err := rt.C.ImageInspect(ctx, "redis:7.4-alpine")
	if err != nil {
		t.Skip("redis image not present: ", err)
	}
	m := Manifest{APIVersion: ManifestVersion, LabID: UniqueLabID("lab-channels"), Project: "test", LeaseSeconds: 300}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{
		{Name: "queue", Image: mq.ID, Role: "broker", Port: 5672, MemoryMB: 1024, Engine: EngineRabbitMQ, Env: map[string]string{
			"RABBITMQ_DEFAULT_USER": DBUser, "RABBITMQ_DEFAULT_PASS": LabSecretValue,
			"RABBITMQ_ENABLED_PLUGINS_FILE": "/var/lib/rabbitmq/enabled_plugins", "RABBITMQ_ENABLED_PLUGINS": "rabbitmq_management"}},
		{Name: "redis", Image: rd.ID, Role: "cache", Port: 6379, MemoryMB: 256, Engine: EngineRedis},
	}
	l, err := rt.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Down(context.Background(), l) })

	b := NewBroker(rt, l)
	created, err := b.Ensure(ctx, "orders.created")
	if err != nil || !created {
		t.Fatalf("ensure: %v %v", created, err)
	}
	ev := workload.Event{ID: "rl-1-0", Class: "OrderCreated.v1", Body: []byte(`{"order_id":7}`)}
	for i := 0; i < 2; i++ {
		if routed, err := b.Publish(ctx, "orders.created", ev); err != nil || !routed {
			t.Fatalf("publish %d: %v %v", i, routed, err)
		}
	}
	if routed, err := b.Publish(ctx, "nobody.listens", ev); err != nil || routed {
		t.Fatalf("event without a queue must be unrouted: %v %v", routed, err)
	}
	if d := b.Depths(ctx, []string{"orders.created"}); d["orders.created"] != 2 {
		t.Fatalf("pending events: %v", d)
	}
	if _, drained := b.WaitDrained(ctx, []string{"orders.created"}, 2*time.Second); drained {
		t.Fatal("a channel holding events is not drained")
	}
	msgs, err := b.Get(ctx, "orders.created", 5)
	if err != nil || len(msgs) != 2 || msgs[0].ID != "rl-1-0" || msgs[1].ID != "rl-1-0" || msgs[0].Class != "OrderCreated.v1" || !strings.Contains(msgs[0].Payload, `"order_id":7`) {
		t.Fatalf("consumed %+v %v", msgs, err)
	}
	if _, drained := b.WaitDrained(ctx, []string{"orders.created"}, 10*time.Second); !drained {
		t.Fatal("consumed channel must drain")
	}

	c := NewCache(rt, l)
	for _, k := range []string{"catalog", "catalog:1", "catalog:2", "other:1"} {
		if err := c.Set(ctx, k, "v"); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Set(ctx, "rolloutlab:flag:new-pricing", "1"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := c.Get(ctx, "rolloutlab:flag:new-pricing"); err != nil || !ok || v != "1" {
		t.Fatalf("flag: %q %v %v", v, ok, err)
	}
	if n, err := c.Invalidate(ctx, "catalog"); err != nil || n != 3 {
		t.Fatalf("invalidate: %d %v", n, err)
	}
	if _, ok, _ := c.Get(ctx, "other:1"); !ok {
		t.Fatal("invalidation must keep other channels")
	}

	// Peers reach the cache by its alias; probe from the broker container (busybox nc, fixed script,
	// host as a positional parameter).
	queue, redis := l.ByAlias("queue"), l.ByAlias("redis")
	ping := func() bool {
		r, err := rt.Exec(ctx, l, queue, []string{"sh", "-c", `printf 'PING\r\n' | nc -w 2 "$0" 6379`, "redis"}, nil)
		return err == nil && strings.Contains(string(r.Stdout), "PONG")
	}
	if !ping() {
		t.Fatal("cache must answer its peers")
	}
	if err := rt.Partition(ctx, l, redis); err != nil {
		t.Fatal(err)
	}
	if ping() {
		t.Fatal("partitioned cache must not answer")
	}
	if err := rt.Heal(ctx, l, redis); err != nil {
		t.Fatal(err)
	}
	if !ping() {
		t.Fatal("healed cache must answer by its alias again")
	}
	if err := rt.Freeze(ctx, l, redis); err != nil {
		t.Fatal(err)
	}
	if ping() {
		t.Fatal("frozen cache must stall")
	}
	if err := rt.Thaw(ctx, l, redis); err != nil {
		t.Fatal(err)
	}
	if !ping() {
		t.Fatal("thawed cache must answer")
	}
}
