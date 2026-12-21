package lab

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
)

func kafkaInv(image string) (*inventory.Inventory, map[string]string) {
	inv := &inventory.Inventory{Infrastructure: []inventory.TopoService{
		{Name: "postgres", Role: "database", Image: "postgres:16-alpine"},
		{Name: "kafka", Role: "broker", Image: image},
	}}
	return inv, map[string]string{"postgres:16-alpine": "postgres@" + fakeDigest, image: "k@" + fakeDigest}
}

// RL-FR-16: an apache/kafka broker in the topology becomes a single-node KRaft broker that
// advertises its in-lab alias, with tmpfs configuration and log dirs; other Kafka images stay
// UNKNOWN notes.
func TestBuildKafkaKRaftHardened(t *testing.T) {
	for _, img := range []string{"apache/kafka:3.9.0", "docker.io/apache/kafka-native:3.9.0", "apache/kafka@sha256:" + strings.Repeat("a", 64)} {
		inv, imgs := kafkaInv(img)
		m, notes, err := Build("lab-k", "p", inv, imgs, 600)
		if err != nil {
			t.Fatal(err)
		}
		if len(Unmodeled(notes)) != 0 {
			t.Fatalf("%s: a driven Kafka broker is not UNKNOWN: %v", img, notes)
		}
		k, _ := (&Lab{Manifest: m}).Decl("kafka")
		if k.Engine != EngineKafka || k.Port != KafkaPort {
			t.Fatalf("%s: decl %+v", img, k)
		}
		for key, want := range map[string]string{"KAFKA_PROCESS_ROLES": "broker,controller", "KAFKA_ADVERTISED_LISTENERS": "PLAINTEXT://kafka:9092",
			"KAFKA_CONTROLLER_QUORUM_VOTERS": "1@localhost:9093", "KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR": "1", "KAFKA_LOG_DIRS": "/var/lib/kafka/data"} {
			if k.Env[key] != want {
				t.Fatalf("%s: env %s=%q, want %q", img, key, k.Env[key], want)
			}
		}
		if _, ok := k.Env["RABBITMQ_DEFAULT_PASS"]; ok {
			t.Fatalf("Kafka gets no RabbitMQ settings: %v", k.Env)
		}
		for _, p := range kafkaWritable {
			if !slices.Contains(k.Tmpfs, p) {
				t.Fatalf("%s: %s must be a tmpfs: %v", img, p, k.Tmpfs)
			}
		}
		if err := m.Validate(); err != nil {
			t.Fatalf("manifest with Kafka must validate: %v", err)
		}
	}
	for _, img := range []string{"bitnami/kafka:3.7", "confluentinc/cp-kafka:7.6.0", "redpandadata/redpanda:v24.1.1"} {
		inv, imgs := kafkaInv(img)
		m, notes, err := Build("lab-k", "p", inv, imgs, 600)
		if err != nil {
			t.Fatal(err)
		}
		if k, _ := (&Lab{Manifest: m}).Decl("kafka"); k.Engine != "" {
			t.Fatalf("%s must not be driven: %+v", img, k)
		}
		if un := Unmodeled(notes); len(un) != 1 || !strings.Contains(un[0], "broker kafka") {
			t.Fatalf("%s must be an UNKNOWN note: %v", img, notes)
		}
	}
	for ref, want := range map[string]string{"apache/kafka:3.9.0": "apache/kafka", "docker.io/apache/kafka": "apache/kafka", "localhost:5000/apache/kafka:1": "apache/kafka",
		"Apache/Kafka@sha256:ab": "apache/kafka", "kafka": "kafka", "registry:5000/mirror/apache/kafka": "mirror/apache/kafka"} {
		if got := imageRepo(ref); got != want {
			t.Fatalf("imageRepo(%s) = %s, want %s", ref, got, want)
		}
	}
}

// RL-FR-16, RL-FR-11: the Kafka container runs as the image's non-root user with a read-only root
// filesystem, no added capabilities and only tmpfs writable paths; readiness is a broker API answer
// with a small tool heap.
func TestKafkaContainerSpecReadOnlyNonRoot(t *testing.T) {
	inv, imgs := kafkaInv("apache/kafka:3.9.0")
	m, _, err := Build("lab-k", "p", inv, imgs, 600)
	if err != nil {
		t.Fatal(err)
	}
	l := &Lab{ID: "lab-k", Network: "rl-lab-k", Manifest: m}
	decl, _ := l.Decl("kafka")
	spec := containerSpec(l, decl, 0, []string{"kafka"}, []string{"/var/lib/kafka/data", "/mnt/shared/config", "/etc/kafka/secrets"})
	if !spec.ReadOnly || spec.User != KafkaUser || strings.HasPrefix(spec.User, "0") || len(spec.CapAdd) != 0 {
		t.Fatalf("spec %+v", spec)
	}
	for _, p := range append([]string{"/var/lib/kafka/data", "/tmp"}, kafkaWritable...) {
		if spec.Tmpfs[p] <= 0 {
			t.Fatalf("%s must be a capped tmpfs: %v", p, spec.Tmpfs)
		}
	}
	if spec.Network != l.Network {
		t.Fatalf("network %s", spec.Network)
	}
	body := createBody(spec)
	hc, _ := body["HostConfig"].(map[string]any)
	if hc["Privileged"] != false || hc["ReadonlyRootfs"] != true || hc["PortBindings"] != nil || len(hc["Binds"].([]string)) != 0 || fmt.Sprint(hc["CapDrop"]) != "[ALL]" {
		t.Fatalf("host config %v", hc)
	}
	// The broker starts as uid 1000 with no capabilities: its tmpfs mounts must belong to that user,
	// or the entrypoint cannot render its configuration (RL-FR-16, RL-FR-11).
	tm, _ := hc["Tmpfs"].(map[string]string)
	for _, p := range append([]string{"/var/lib/kafka/data", "/tmp"}, kafkaWritable...) {
		if !strings.Contains(tm[p], "uid=1000,gid=1000") || !strings.Contains(tm[p], "nosuid,nodev") {
			t.Fatalf("tmpfs %s options %q", p, tm[p])
		}
	}
	// Compression codecs (snappy, zstd) load native libraries they extract at run time: only the
	// small dedicated native dir is exec, every other tmpfs stays noexec (Docker's default).
	if o := tm[kafkaNativeDir]; !strings.Contains(o, ",exec") || !strings.Contains(o, "nosuid,nodev") || !strings.Contains(o, "size=32m") || !strings.Contains(o, "uid=1000") {
		t.Fatalf("native dir options %q", o)
	}
	for p, o := range tm {
		if p != kafkaNativeDir && strings.Contains(o, "exec") {
			t.Fatalf("only the native dir may be exec: %s %q", p, o)
		}
	}
	opts := decl.Env["KAFKA_OPTS"]
	for _, want := range []string{"-Dorg.xerial.snappy.tempdir=" + kafkaNativeDir, "-DZstdTempFolder=" + kafkaNativeDir} {
		if !strings.Contains(opts, want) {
			t.Fatalf("KAFKA_OPTS %q lacks %s", opts, want)
		}
	}
	other := createBody(containerSpec(l, ContainerDecl{Name: "redis", Image: "r", Role: "cache", Engine: EngineRedis}, 0, []string{"redis"}, nil))
	for p, o := range other["HostConfig"].(map[string]any)["Tmpfs"].(map[string]string) {
		if strings.Contains(o, "uid=") {
			t.Fatalf("only Kafka tmpfs mounts get an owner: %s %q", p, o)
		}
	}
	probe := engineReady(EngineKafka)
	if len(probe) != 1 || !strings.HasSuffix(probe[0][0], "kafka-broker-api-versions.sh") || probe[0][len(probe[0])-1] != "localhost:9092" {
		t.Fatalf("readiness %v", probe)
	}
	if env := engineExecEnv(EngineKafka); len(env) != 1 || !strings.Contains(env[0], "-Xmx128m") {
		t.Fatalf("probe env %v", env)
	}
	if engineExecEnv(EngineRedis) != nil || engineReady(EngineMemcached) != nil {
		t.Fatal("only Kafka probes get an env; memcached is ready when running")
	}
}

// RL-FR-16: Kafka depth is the largest consumer-group lag, per partition end - committed (end - log
// start without a commit); without any group every retained event is pending.
func TestKafkaDepthFromOffsets(t *testing.T) {
	ends := map[int32]int64{0: 10, 1: 5, 2: 0}
	starts := map[int32]int64{0: 2, 1: 0, 2: 0}
	d, parts := kafkaDepth(kafkaOffsets{End: ends, Start: starts})
	if d != 13 || !slices.Equal(parts, []int{8, 5, 0}) {
		t.Fatalf("no group: %d %v", d, parts)
	}
	d, parts = kafkaDepth(kafkaOffsets{End: ends, Start: starts, Committed: map[string]map[int32]int64{
		"billing":   {0: 10, 1: 5, 2: 0},
		"reporting": {0: 7, 1: -1},
	}})
	// reporting: p0 3, p1 5 (no commit: end - start), p2 0 -> 8; billing drained.
	if d != 8 || !slices.Equal(parts, []int{3, 5, 0}) {
		t.Fatalf("groups: %d %v", d, parts)
	}
	d, _ = kafkaDepth(kafkaOffsets{End: ends, Start: starts, Committed: map[string]map[int32]int64{"billing": {0: 10, 1: 5, 2: 0}}, Declared: []string{"billing", "shipping"}})
	if d != 13 {
		t.Fatalf("a declared group that never committed consumed nothing: %d", d)
	}
	d, _ = kafkaDepth(kafkaOffsets{End: ends, Start: starts, Committed: map[string]map[int32]int64{"billing": {0: 10, 1: 5, 2: 0}}})
	if d != 0 {
		t.Fatalf("a group at the end is drained: %d", d)
	}
}

// RL-FR-16, SD-05: the Kafka client dials only the broker container, whatever address the broker
// advertises.
func TestKafkaDialerPinsBroker(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			c.Close()
		}
	}()
	dial := pinnedDialer(ln.Addr().String())
	for _, host := range []string{"kafka:9092", "evil.example.com:9092"} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		c, err := dial(ctx, "tcp", host)
		cancel()
		if err != nil {
			t.Fatalf("dial %s: %v", host, err)
		}
		if c.RemoteAddr().String() != ln.Addr().String() {
			t.Fatalf("dialed %s for %s", c.RemoteAddr(), host)
		}
		c.Close()
		<-accepted
	}
	l := &Lab{Instances: map[string]*Instance{"rl-x-kafka": {Name: "rl-x-kafka", Engine: EngineKafka, Host: "rl-x-kafka"}}}
	k, err := NewKafka(l)
	if err != nil || k == nil {
		t.Fatalf("driver %v %v", k, err)
	}
	defer k.Close()
	if k.addr != "rl-x-kafka:9092" || k.Engine() != EngineKafka {
		t.Fatalf("driver addr %s", k.addr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if d := k.Depths(ctx, []string{"orders"}); d["orders"] != -1 {
		t.Fatalf("unreachable broker must read -1: %v", d)
	}
	if b, err := NewKafka(&Lab{Instances: map[string]*Instance{}}); b != nil || err != nil {
		t.Fatal("no engine, no driver")
	}
}
