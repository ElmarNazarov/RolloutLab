package lab

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
)

func listed(topic string, offs map[int32]int64, perr map[int32]error) kadm.ListedOffsets {
	m := map[int32]kadm.ListedOffset{}
	for p, o := range offs {
		m[p] = kadm.ListedOffset{Topic: topic, Partition: p, Offset: o, Err: perr[p]}
	}
	return kadm.ListedOffsets{topic: m}
}

func committed(group, topic string, at map[int32]int64, err error) kadm.FetchOffsetsResponse {
	r := kadm.FetchOffsetsResponse{Group: group, Err: err, Fetched: kadm.OffsetResponses{}}
	if at != nil {
		m := map[int32]kadm.OffsetResponse{}
		for p, o := range at {
			m[p] = kadm.OffsetResponse{Offset: kadm.Offset{Topic: topic, Partition: p, At: o}}
		}
		r.Fetched[topic] = m
	}
	return r
}

// RL-FR-16: offsets of one topic become exact per-partition depth; a declared group the broker does
// not know yet has committed nothing (depth is everything retained), errors of undeclared groups
// are ignored, and a group whose coordinator is unavailable or a partition error is surfaced so
// the read is retried and finally reported as -1, never 0.
func TestKafkaTopicOffsetsAndErrors(t *testing.T) {
	ends := listed("orders", map[int32]int64{0: 2, 1: 2, 2: 2}, nil)
	starts := listed("orders", map[int32]int64{0: 0, 1: 0, 2: 0}, nil)

	in, err := topicOffsets("orders", ends, starts, kadm.FetchOffsetsResponses{
		"billing": committed("billing", "", nil, kerr.GroupIDNotFound),
		"other":   committed("other", "", nil, kerr.CoordinatorNotAvailable),
	}, []string{"billing"})
	if err != nil {
		t.Fatal(err)
	}
	if d, parts := kafkaDepth(in); d != 6 || len(parts) != 3 || parts[0] != 2 {
		t.Fatalf("unknown declared group: depth %d parts %v", d, parts)
	}

	in, err = topicOffsets("orders", ends, starts, kadm.FetchOffsetsResponses{
		"billing": committed("billing", "orders", map[int32]int64{0: 2, 1: 1, 2: 2}, nil),
	}, []string{"billing"})
	if err != nil {
		t.Fatal(err)
	}
	if d, parts := kafkaDepth(in); d != 1 || parts[1] != 1 {
		t.Fatalf("committed group: depth %d parts %v", d, parts)
	}

	for name, c := range map[string]struct {
		ends, starts kadm.ListedOffsets
		fetched      kadm.FetchOffsetsResponses
		want         string
	}{
		"coordinator": {ends, starts, kadm.FetchOffsetsResponses{"billing": committed("billing", "", nil, kerr.CoordinatorNotAvailable)}, "COORDINATOR_NOT_AVAILABLE"},
		"no topic":    {kadm.ListedOffsets{}, starts, nil, "no end offsets"},
		"partition":   {listed("orders", map[int32]int64{0: 2}, map[int32]error{0: kerr.UnknownTopicOrPartition}), starts, nil, "UNKNOWN_TOPIC_OR_PARTITION"},
		"no start":    {ends, kadm.ListedOffsets{}, nil, "no start offset"},
	} {
		if _, err := topicOffsets("orders", c.ends, c.starts, c.fetched, []string{"billing"}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", name, err, c.want)
		}
	}
}

// RL-FR-16: a failing depth read is retried until it succeeds; a persistent failure keeps -1 and
// names the cause.
func TestKafkaDepthsRetryThenReportUnreadable(t *testing.T) {
	old := depthRetry
	depthRetry = 2 * time.Second
	defer func() { depthRetry = old }()

	calls := 0
	k := &Kafka{read: func(context.Context, []string) (map[string]int, map[string][]int, error) {
		calls++
		if calls < 3 {
			return map[string]int{"orders": -1}, map[string][]int{}, kerr.CoordinatorNotAvailable
		}
		return map[string]int{"orders": 4}, map[string][]int{"orders": {2, 2}}, nil
	}}
	if d := k.Depths(context.Background(), []string{"orders"}); d["orders"] != 4 || calls != 3 || k.DepthError() != "" {
		t.Fatalf("retry: depth %v calls %d err %q", d, calls, k.DepthError())
	}
	if p := k.Partitions(); len(p["orders"]) != 2 {
		t.Fatalf("partitions %v", p)
	}

	depthRetry = 300 * time.Millisecond
	k.read = func(context.Context, []string) (map[string]int, map[string][]int, error) {
		return map[string]int{"orders": -1}, map[string][]int{}, errors.New("list end offsets: broken")
	}
	if d := k.Depths(context.Background(), []string{"orders"}); d["orders"] != -1 || !strings.Contains(k.DepthError(), "broken") {
		t.Fatalf("persistent: depth %v err %q", d, k.DepthError())
	}
}
