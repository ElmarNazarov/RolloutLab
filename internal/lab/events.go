package lab

import (
	"context"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// EventBroker is a lab event broker the rehearsal drives (RL-FR-16): RabbitMQ (Broker) or Kafka.
type EventBroker interface {
	workload.Publisher
	Engine() string
	// SetRoutes installs the channel topology read from the approved contracts.
	SetRoutes(routes map[string]ChannelRoute)
	// Ensure makes sure the channel retains events published before a consumer subscribes.
	Ensure(ctx context.Context, channel string) (created bool, err error)
	// Depths returns exact pending events per channel; -1 when unreadable, never 0.
	Depths(ctx context.Context, channels []string) map[string]int
	WaitDrained(ctx context.Context, channels []string, timeout time.Duration) (map[string]int, bool)
	// Partitions returns the per-partition pending events of the last depth read (nil for brokers
	// without partitions).
	Partitions() map[string][]int
	Close()
}

// ChannelRoute is the broker topology of one channel from the approved contracts (RL-FR-16).
type ChannelRoute struct {
	// Exchange and ExchangeType (direct|topic|fanout) name the RabbitMQ exchange events are
	// published to; empty means a queue named after the channel on the default exchange.
	Exchange     string `json:"exchange,omitempty"`
	ExchangeType string `json:"exchangeType,omitempty"`
	// RoutingKeys maps an event class to its writer's routing key (default: the channel name).
	RoutingKeys map[string]string `json:"routingKeys,omitempty"`
	// Bindings are the reader queues bound to the exchange.
	Bindings []Binding `json:"bindings,omitempty"`
	// Partitions is the Kafka partition count of the topic; Groups are the readers' consumer groups.
	Partitions int      `json:"partitions,omitempty"`
	Groups     []string `json:"groups,omitempty"`
}

// Binding binds a reader queue to an exchange with a binding key.
type Binding struct {
	Queue string `json:"queue"`
	Key   string `json:"key"`
}

// bindings returns the queues receiving a channel: the declared bindings, else one queue named
// after the channel (bound with the channel name on an exchange).
func (r ChannelRoute) bindings(channel string) []Binding {
	if len(r.Bindings) > 0 {
		return r.Bindings
	}
	key := channel
	if r.ExchangeType == "fanout" {
		key = ""
	}
	return []Binding{{Queue: channel, Key: key}}
}

// routingKey is the key a class is published with.
func (r ChannelRoute) routingKey(channel, class string) string {
	if k, ok := r.RoutingKeys[class]; ok && k != "" {
		return k
	}
	if k, ok := r.RoutingKeys[""]; ok && k != "" {
		return k
	}
	return channel
}

// NewEventBroker returns the driver of the lab's event broker (RabbitMQ or Kafka), or nil when the
// lab runs none.
func NewEventBroker(rt Runtime, l *Lab) (EventBroker, error) {
	if b := NewBroker(rt, l); b != nil {
		return b, nil
	}
	k, err := NewKafka(l)
	if err != nil || k == nil {
		return nil, err
	}
	return k, nil
}

// waitDrained polls depths until every channel holds no pending event on two consecutive reads
// (an event in flight between the publish call and its queue is not missed), or until timeout. It
// returns the last depths read; drained is false when some channel still holds events or its
// depth could not be read.
func waitDrained(ctx context.Context, depths func(context.Context, []string) map[string]int, channels []string, timeout time.Duration) (map[string]int, bool) {
	deadline := time.Now().Add(timeout)
	zeros := 0
	var last map[string]int
	for {
		last = depths(ctx, channels)
		empty := true
		for _, n := range last {
			if n != 0 {
				empty = false
			}
		}
		if empty {
			zeros++
			if zeros >= 2 {
				return last, true
			}
		} else {
			zeros = 0
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return last, false
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// CacheEngine is a lab cache the rehearsal drives (RL-FR-17): Redis-protocol (Cache) or Memcached.
type CacheEngine interface {
	Engine() string
	Set(ctx context.Context, key, value string) error
	Get(ctx context.Context, key string) (string, bool, error)
	// InvalidateMatching deletes every key matched by one of the matches and returns how many.
	InvalidateMatching(ctx context.Context, matches []KeyMatch) (int, error)
}

// NewCacheEngine returns the driver of the lab's cache (Redis-protocol or Memcached), or nil.
func NewCacheEngine(rt Runtime, l *Lab) CacheEngine {
	if c := NewCache(rt, l); c != nil {
		return c
	}
	if m := NewMemcached(l); m != nil {
		return m
	}
	return nil
}

// KeyMatch selects cache keys: exactly Prefix, or (Wildcard) every key starting with Prefix and
// ending with Suffix.
type KeyMatch struct {
	Prefix   string
	Suffix   string
	Wildcard bool
}

// Match reports whether key is selected.
func (m KeyMatch) Match(key string) bool {
	if !m.Wildcard {
		return key == m.Prefix
	}
	return len(key) >= len(m.Prefix)+len(m.Suffix) && strings.HasPrefix(key, m.Prefix) && strings.HasSuffix(key, m.Suffix)
}

// KeyMatches returns the keys of a cache channel (RL-FR-17): the contract's key pattern with its
// placeholder as wildcard, or by default the key equal to the channel name and every key under
// "<channel>:".
func KeyMatches(channel, pattern string) []KeyMatch {
	if i, j := strings.Index(pattern, "{"), strings.Index(pattern, "}"); i >= 0 && j > i {
		return []KeyMatch{{Prefix: pattern[:i], Suffix: pattern[j+1:], Wildcard: true}}
	}
	return []KeyMatch{{Prefix: channel + ":", Wildcard: true}, {Prefix: channel}}
}

// KeyFor renders a contract key pattern for one placeholder value; without a pattern the key is
// "<channel>:<value>".
func KeyFor(channel, pattern, value string) string {
	if i, j := strings.Index(pattern, "{"), strings.Index(pattern, "}"); i >= 0 && j > i {
		return pattern[:i] + value + pattern[j+1:]
	}
	return channel + ":" + value
}
