package lab

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// KafkaPort is the client listener of the lab's Kafka broker.
const KafkaPort = 9092

// KafkaUser is the non-root user of the apache/kafka images (appuser).
const KafkaUser = "1000:1000"

// kafkaClusterID is the fixed KRaft cluster id of lab brokers (base64url of 16 bytes); labs are
// ephemeral and never joined to each other.
const kafkaClusterID = "cm9sbG91dGxhYmthZmthMQ"

// kafkaWritable are the directories the apache/kafka entrypoint writes besides its data VOLUME:
// the rendered configuration and the server logs. Each becomes a capped tmpfs over the read-only
// rootfs (RL-FR-11).
var kafkaWritable = []string{"/opt/kafka/config", "/opt/kafka/logs"}

// kafkaNativeDir is where the broker's compression codecs (snappy-java, zstd-jni) extract the native
// libraries they load. Every other tmpfs is noexec, so a produce with such a codec would fail with
// an unexpected server error; this one small tmpfs is exec (still nosuid, nodev, owned by the
// broker user) and nothing else is (RL-FR-16, RL-FR-11).
const kafkaNativeDir = "/opt/kafka/native"

// kafkaNativeMB caps the native library tmpfs.
const kafkaNativeMB = 32

// kafkaEnv configures a single-node KRaft broker that advertises its in-lab alias (RL-FR-16).
func kafkaEnv(alias string) map[string]string {
	port := strconv.Itoa(KafkaPort)
	return map[string]string{
		"CLUSTER_ID":                                     kafkaClusterID,
		"KAFKA_NODE_ID":                                  "1",
		"KAFKA_PROCESS_ROLES":                            "broker,controller",
		"KAFKA_LISTENERS":                                "PLAINTEXT://:" + port + ",CONTROLLER://localhost:9093",
		"KAFKA_ADVERTISED_LISTENERS":                     "PLAINTEXT://" + alias + ":" + port,
		"KAFKA_CONTROLLER_LISTENER_NAMES":                "CONTROLLER",
		"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":           "CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT",
		"KAFKA_INTER_BROKER_LISTENER_NAME":               "PLAINTEXT",
		"KAFKA_CONTROLLER_QUORUM_VOTERS":                 "1@localhost:9093",
		"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":         "1",
		"KAFKA_OFFSETS_TOPIC_NUM_PARTITIONS":             "1",
		"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
		"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
		"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS":         "0",
		"KAFKA_NUM_PARTITIONS":                           "1",
		"KAFKA_LOG_DIRS":                                 "/var/lib/kafka/data",
		"KAFKA_HEAP_OPTS":                                "-Xmx512m -Xms256m",
		"LOG_DIR":                                        "/opt/kafka/logs",
		"KAFKA_OPTS":                                     "-Dorg.xerial.snappy.tempdir=" + kafkaNativeDir + " -DZstdTempFolder=" + kafkaNativeDir,
	}
}

// Kafka drives the lab's Kafka broker (RL-FR-16) from the worker with a pure-Go client: events are
// produced to the topic named by the channel, and depths are exact per-partition consumer lags
// read from the broker's offsets. The client dials only the broker container: every address the
// broker advertises (its in-lab alias, ambiguous across parallel labs) maps to the container's
// unique name (SD-05).
type Kafka struct {
	in     *Instance
	addr   string
	cl     *kgo.Client
	adm    *kadm.Client
	mu     sync.Mutex
	routes map[string]ChannelRoute
	// parts are the per-partition pending events of the last depth read.
	parts   map[string][]int
	ensured map[string]bool
	// depthErr is why the last depth read failed; read replaces readDepths in tests.
	depthErr error
	read     func(ctx context.Context, channels []string) (map[string]int, map[string][]int, error)
}

// NewKafka returns the driver of the lab's Kafka broker, or nil when the lab has none.
func NewKafka(l *Lab) (*Kafka, error) {
	in := l.byEngine(EngineKafka)
	if in == nil {
		return nil, nil
	}
	addr := net.JoinHostPort(in.Host, strconv.Itoa(KafkaPort))
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(addr),
		kgo.Dialer(pinnedDialer(addr)),
		kgo.ClientID("rolloutlab-lab"),
		kgo.RequestTimeoutOverhead(10*time.Second),
		kgo.ProducerLinger(0),
		// Lab events are stored as produced: consumers read the exact encoded payload.
		kgo.ProducerBatchCompression(kgo.NoCompression()),
	)
	if err != nil {
		return nil, err
	}
	return &Kafka{in: in, addr: addr, cl: cl, adm: kadm.NewClient(cl), routes: map[string]ChannelRoute{}, parts: map[string][]int{}, ensured: map[string]bool{}}, nil
}

// pinnedDialer dials addr whatever host the client asks for (SD-05).
func pinnedDialer(addr string) func(ctx context.Context, network, host string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 10 * time.Second}
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, addr)
	}
}

// Engine implements EventBroker.
func (k *Kafka) Engine() string { return EngineKafka }

// SetRoutes implements EventBroker: partitions and consumer groups per channel.
func (k *Kafka) SetRoutes(routes map[string]ChannelRoute) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.routes = routes
}

func (k *Kafka) route(channel string) ChannelRoute {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.routes[channel]
}

// Close releases the client.
func (k *Kafka) Close() { k.cl.Close() }

// Ensure creates the channel's topic with the contract's partition count when it does not exist,
// so events produced before a consumer subscribes are retained (created reports that the lab
// created it).
func (k *Kafka) Ensure(ctx context.Context, channel string) (bool, error) {
	k.mu.Lock()
	done := k.ensured[channel]
	k.mu.Unlock()
	if done {
		return false, nil
	}
	tds, err := k.adm.ListTopics(ctx, channel)
	if err != nil {
		return false, fmt.Errorf("list topic %s: %w", channel, err)
	}
	created := false
	if td, ok := tds[channel]; !ok || td.Err != nil {
		parts := int32(max(k.route(channel).Partitions, 1))
		res, err := k.adm.CreateTopics(ctx, parts, 1, nil, channel)
		if err != nil {
			return false, fmt.Errorf("create topic %s: %w", channel, err)
		}
		if r, ok := res[channel]; ok && r.Err != nil && !errors.Is(r.Err, kerr.TopicAlreadyExists) {
			return false, fmt.Errorf("create topic %s: %w", channel, r.Err)
		}
		created = true
	}
	k.mu.Lock()
	k.ensured[channel] = true
	k.mu.Unlock()
	return created, nil
}

// Publish produces one event (workload.Publisher). The record key is the payload key field when
// the contract declares one, else the event id; headers carry the event class, id, production
// order and content type. A produced event is always routed (Kafka retains it in the topic).
func (k *Kafka) Publish(ctx context.Context, channel string, ev workload.Event) (bool, error) {
	key := ev.Key
	if key == "" {
		key = ev.ID
	}
	rec := &kgo.Record{Topic: channel, Key: []byte(key), Value: ev.Body, Headers: []kgo.RecordHeader{
		{Key: "x-rolloutlab-event-id", Value: []byte(ev.ID)},
		{Key: "x-rolloutlab-event-class", Value: []byte(ev.Class)},
		{Key: "x-rolloutlab-seq", Value: []byte(strconv.Itoa(ev.Seq))},
		{Key: "content-type", Value: []byte(contentTypeOr(ev.ContentType))},
	}}
	if err := k.cl.ProduceSync(ctx, rec).FirstErr(); err != nil {
		return false, err
	}
	return true, nil
}

func contentTypeOr(ct string) string {
	if ct == "" {
		return workload.ContentJSON
	}
	return ct
}

// depthRetry bounds how long a depth read retries transient broker errors (the group coordinator
// is created lazily with the offsets topic and answers COORDINATOR_NOT_AVAILABLE for a moment).
var depthRetry = 5 * time.Second

// Depths returns each channel's exact pending events (see kafkaDepth). Errors are retried briefly;
// a channel whose offsets still cannot be read is -1, never 0, and DepthError says why (RL-FR-16).
func (k *Kafka) Depths(ctx context.Context, channels []string) map[string]int {
	read := k.read
	if read == nil {
		read = k.readDepths
	}
	deadline := time.Now().Add(depthRetry)
	for {
		out, parts, err := read(ctx, channels)
		k.mu.Lock()
		k.parts, k.depthErr = parts, err
		k.mu.Unlock()
		if err == nil || time.Now().After(deadline) || ctx.Err() != nil {
			return out
		}
		select {
		case <-ctx.Done():
			return out
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// DepthError is why the last depth read left channels unreadable ("" when it succeeded).
func (k *Kafka) DepthError() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.depthErr == nil {
		return ""
	}
	return k.depthErr.Error()
}

// readDepths reads offsets once. Every channel it could not read is -1 and the error names it.
func (k *Kafka) readDepths(ctx context.Context, channels []string) (map[string]int, map[string][]int, error) {
	out := map[string]int{}
	parts := map[string][]int{}
	for _, ch := range channels {
		out[ch] = -1
	}
	if len(channels) == 0 {
		return out, parts, nil
	}
	ends, err := k.adm.ListEndOffsets(ctx, channels...)
	if err != nil {
		return out, parts, fmt.Errorf("list end offsets: %w", err)
	}
	starts, err := k.adm.ListStartOffsets(ctx, channels...)
	if err != nil {
		return out, parts, fmt.Errorf("list start offsets: %w", err)
	}
	groups := map[string]bool{}
	for _, ch := range channels {
		for _, g := range k.route(ch).Groups {
			groups[g] = true
		}
	}
	listed, err := k.adm.ListGroups(ctx)
	if err != nil {
		return out, parts, fmt.Errorf("list groups: %w", err)
	}
	for _, g := range listed.Groups() {
		groups[g] = true
	}
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	sort.Strings(names)
	var fetched kadm.FetchOffsetsResponses
	if len(names) > 0 {
		fetched = k.adm.FetchManyOffsets(ctx, names...)
	}
	var errs []error
	for _, ch := range channels {
		in, err := topicOffsets(ch, ends, starts, fetched, k.route(ch).Groups)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out[ch], parts[ch] = kafkaDepth(in)
	}
	return out, parts, errors.Join(errs...)
}

// topicOffsets gathers one topic's offsets. A missing topic, a partition error or an error
// fetching a declared group's commits makes the topic unreadable; a declared group the broker does
// not know has committed nothing; errors of groups that merely exist elsewhere are ignored.
func topicOffsets(topic string, ends, starts kadm.ListedOffsets, fetched kadm.FetchOffsetsResponses, declared []string) (kafkaOffsets, error) {
	in := kafkaOffsets{End: map[int32]int64{}, Start: map[int32]int64{}, Committed: map[string]map[int32]int64{}, Declared: declared}
	if len(ends[topic]) == 0 {
		return in, fmt.Errorf("topic %s: no end offsets", topic)
	}
	for p, o := range ends[topic] {
		if o.Err != nil {
			return in, fmt.Errorf("topic %s partition %d end offset: %w", topic, p, o.Err)
		}
		in.End[p] = o.Offset
	}
	for p := range in.End {
		o, ok := starts[topic][p]
		if !ok {
			return in, fmt.Errorf("topic %s partition %d: no start offset", topic, p)
		}
		if o.Err != nil {
			return in, fmt.Errorf("topic %s partition %d start offset: %w", topic, p, o.Err)
		}
		in.Start[p] = o.Offset
	}
	names := make([]string, 0, len(fetched))
	for g := range fetched {
		names = append(names, g)
	}
	sort.Strings(names)
	for _, g := range names {
		r := fetched[g]
		mine := slicesContains(declared, g)
		if r.Err != nil {
			if mine && !errors.Is(r.Err, kerr.GroupIDNotFound) {
				return in, fmt.Errorf("topic %s group %s offsets: %w", topic, g, r.Err)
			}
			continue
		}
		for p, o := range r.Fetched[topic] {
			if o.Err != nil {
				if mine {
					return in, fmt.Errorf("topic %s group %s partition %d: %w", topic, g, p, o.Err)
				}
				continue
			}
			if in.Committed[g] == nil {
				in.Committed[g] = map[int32]int64{}
			}
			in.Committed[g][p] = o.At
		}
	}
	return in, nil
}

func (k *Kafka) setParts(p map[string][]int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.parts = p
}

// Partitions implements EventBroker: the per-partition pending events of the last depth read.
func (k *Kafka) Partitions() map[string][]int {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make(map[string][]int, len(k.parts))
	for ch, p := range k.parts {
		out[ch] = append([]int(nil), p...)
	}
	return out
}

// WaitDrained implements EventBroker.
func (k *Kafka) WaitDrained(ctx context.Context, channels []string, timeout time.Duration) (map[string]int, bool) {
	return waitDrained(ctx, k.Depths, channels, timeout)
}

// kafkaOffsets are the offsets of one topic: log end and start per partition, committed offsets per
// consumer group and partition (absent or negative: no commit) and the groups reader contracts
// declare.
type kafkaOffsets struct {
	End, Start map[int32]int64
	Committed  map[string]map[int32]int64
	Declared   []string
}

// kafkaDepth computes a topic's pending events (RL-FR-16). The groups considered are the declared
// ones plus every group that committed an offset on the topic. A group's lag on a partition is
// end - committed, or end - log start without a commit (it consumed nothing); the topic's depth is
// the largest group total (every group must consume every event) and per partition the largest
// group lag. Without any group every retained event is pending (end - log start), like a durable
// queue nobody consumes.
func kafkaDepth(in kafkaOffsets) (int, []int) {
	n := 0
	for p := range in.End {
		n = max(n, int(p)+1)
	}
	parts := make([]int, n)
	groups := map[string]bool{}
	for _, g := range in.Declared {
		groups[g] = true
	}
	for g, cs := range in.Committed {
		for _, at := range cs {
			if at >= 0 {
				groups[g] = true
			}
		}
	}
	retained := func(p int32) int64 {
		s := in.Start[p]
		if s < 0 {
			s = 0
		}
		return max(in.End[p]-s, 0)
	}
	if len(groups) == 0 {
		total := 0
		for p := range in.End {
			parts[p] = int(retained(p))
			total += parts[p]
		}
		return total, parts
	}
	depth := 0
	for g := range groups {
		total := 0
		for p, end := range in.End {
			lag := retained(p)
			if at, ok := in.Committed[g][p]; ok && at >= 0 {
				lag = max(end-at, 0)
			}
			total += int(lag)
			parts[p] = max(parts[p], int(lag))
		}
		depth = max(depth, total)
	}
	return depth, parts
}

func slicesContains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
