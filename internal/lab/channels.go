package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// BrokerAdminPort is the RabbitMQ management API port inside the lab broker container.
const BrokerAdminPort = 15672

// Broker drives the lab's RabbitMQ broker (RL-FR-16): it delivers workload events to lab channels
// through the management API (dialing only the broker container) and reads exact queue depths
// with rabbitmqctl inside the container (fixed argv, never shell text). A channel is a queue on the
// default exchange: the routing key is the channel name.
type Broker struct {
	rt   Runtime
	l    *Lab
	in   *Instance
	base string
	c    *http.Client
	mu   sync.Mutex
	// ensured channels already have a queue.
	ensured map[string]bool
}

// NewBroker returns the driver of the lab's RabbitMQ broker, or nil when the lab has none.
func NewBroker(rt Runtime, l *Lab) *Broker {
	in := l.byEngine(EngineRabbitMQ)
	if in == nil {
		return nil
	}
	addr := net.JoinHostPort(in.Host, strconv.Itoa(BrokerAdminPort))
	hosts := &workload.LabHosts{}
	hosts.Allow(addr)
	return &Broker{rt: rt, l: l, in: in, base: "http://" + addr + "/api", c: workload.NewLabClient(10*time.Second, hosts), ensured: map[string]bool{}}
}

// Cache returns the driver of the lab's Redis-protocol cache, or nil when the lab has none.
func NewCache(rt Runtime, l *Lab) *Cache {
	in := l.byEngine(EngineRedis)
	if in == nil {
		return nil
	}
	return &Cache{rt: rt, l: l, in: in}
}

func (l *Lab) byEngine(engine string) *Instance {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out *Instance
	for _, in := range l.Instances {
		if in.Engine == engine && (out == nil || in.Name < out.Name) {
			out = in
		}
	}
	return out
}

func (b *Broker) api(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.SetBasicAuth(DBUser, LabSecretValue)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, nil
}

func queuePath(channel string) string { return "/queues/%2F/" + url.PathEscape(channel) }

// Ensure makes sure a queue receives the channel, declaring a durable one when no consumer did, so
// events published before a consumer subscribes stay pending instead of being dropped. created
// reports that the lab declared it.
func (b *Broker) Ensure(ctx context.Context, channel string) (created bool, err error) {
	b.mu.Lock()
	done := b.ensured[channel]
	b.mu.Unlock()
	if done {
		return false, nil
	}
	st, data, err := b.api(ctx, http.MethodGet, queuePath(channel), nil)
	if err != nil {
		return false, err
	}
	switch st {
	case http.StatusOK:
	case http.StatusNotFound:
		st, data, err = b.api(ctx, http.MethodPut, queuePath(channel), map[string]any{"durable": true, "auto_delete": false})
		if err != nil {
			return false, err
		}
		if st >= 300 {
			return false, fmt.Errorf("declare queue %s: %d %s", channel, st, truncate(data))
		}
		created = true
	default:
		return false, fmt.Errorf("inspect queue %s: %d %s", channel, st, truncate(data))
	}
	b.mu.Lock()
	b.ensured[channel] = true
	b.mu.Unlock()
	return created, nil
}

// Publish delivers one event to a channel (workload.Publisher). The event class travels as the
// message type and the x-rolloutlab-event-class header; the message id is the event id, identical
// for a duplicate delivery.
func (b *Broker) Publish(ctx context.Context, channel string, ev workload.Event) (bool, error) {
	props := map[string]any{"message_id": ev.ID, "delivery_mode": 2, "content_type": "application/json"}
	if ev.Class != "" {
		props["type"] = ev.Class
		props["headers"] = map[string]any{"x-rolloutlab-event-class": ev.Class}
	}
	st, data, err := b.api(ctx, http.MethodPost, "/exchanges/%2F/amq.default/publish", map[string]any{
		"properties": props, "routing_key": channel, "payload": string(ev.Body), "payload_encoding": "string",
	})
	if err != nil {
		return false, err
	}
	if st >= 300 {
		return false, fmt.Errorf("publish: %d %s", st, truncate(data))
	}
	var out struct {
		Routed bool `json:"routed"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return false, fmt.Errorf("publish: %v", err)
	}
	return out.Routed, nil
}

// Message is an event read back from a channel (tests and evidence only).
type Message struct {
	ID      string `json:"id"`
	Class   string `json:"class"`
	Payload string `json:"payload"`
	// Redelivered is the broker's redelivery flag.
	Redelivered bool `json:"redelivered"`
}

// Get removes up to n events from a channel.
func (b *Broker) Get(ctx context.Context, channel string, n int) ([]Message, error) {
	st, data, err := b.api(ctx, http.MethodPost, queuePath(channel)+"/get", map[string]any{"count": n, "ackmode": "ack_requeue_false", "encoding": "auto"})
	if err != nil {
		return nil, err
	}
	if st >= 300 {
		return nil, fmt.Errorf("get %s: %d %s", channel, st, truncate(data))
	}
	var raw []struct {
		Payload     string `json:"payload"`
		Redelivered bool   `json:"redelivered"`
		Properties  struct {
			MessageID string `json:"message_id"`
			Type      string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(raw))
	for _, m := range raw {
		out = append(out, Message{ID: m.Properties.MessageID, Class: m.Properties.Type, Payload: m.Payload, Redelivered: m.Redelivered})
	}
	return out, nil
}

// Depths returns the exact pending events (ready plus unacknowledged) of the given channels, read
// from the queue processes with rabbitmqctl (the management statistics lag by seconds and could
// report a queue as drained too early). A channel without a queue has depth 0; a channel whose
// depth could not be read is -1, never 0 (RL-FR-16).
func (b *Broker) Depths(ctx context.Context, channels []string) map[string]int {
	out := map[string]int{}
	for _, ch := range channels {
		out[ch] = -1
	}
	r, err := b.rt.Exec(ctx, b.l, b.in, []string{"rabbitmqctl", "-q", "list_queues", "--no-table-headers", "name", "messages_ready", "messages_unacknowledged"}, nil)
	if err != nil || r.ExitCode != 0 {
		return out
	}
	seen := map[string]int{}
	for _, line := range strings.Split(string(r.Stdout), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		ready, e1 := strconv.Atoi(f[len(f)-2])
		unacked, e2 := strconv.Atoi(f[len(f)-1])
		if e1 != nil || e2 != nil {
			continue
		}
		seen[strings.Join(f[:len(f)-2], " ")] = ready + unacked
	}
	for _, ch := range channels {
		if n, ok := seen[ch]; ok {
			out[ch] = n
		} else {
			out[ch] = 0
		}
	}
	return out
}

// WaitDrained polls the channels until every one holds no pending event on two consecutive reads
// (an event in flight between the publish call and its queue is not missed), or until timeout. It
// returns the last depths read; drained is false when some channel still holds events or its
// depth could not be read.
func (b *Broker) WaitDrained(ctx context.Context, channels []string, timeout time.Duration) (map[string]int, bool) {
	deadline := time.Now().Add(timeout)
	zeros := 0
	var last map[string]int
	for {
		last = b.Depths(ctx, channels)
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

// Cache drives the lab's Redis-protocol cache (RL-FR-17) with redis-cli inside the cache container
// (fixed argv, keys passed as separate arguments, never shell text).
type Cache struct {
	rt Runtime
	l  *Lab
	in *Instance
}

func (c *Cache) cli(ctx context.Context, args ...string) (string, error) {
	r, err := c.rt.Exec(ctx, c.l, c.in, append([]string{"redis-cli", "-h", "127.0.0.1"}, args...), nil)
	if err != nil {
		return "", err
	}
	if r.ExitCode != 0 {
		return "", domain.E(domain.CodeInternal, "redis-cli %s: exit %d: %s", args[0], r.ExitCode, truncate(r.Stderr))
	}
	out := strings.TrimRight(string(r.Stdout), "\r\n")
	if strings.HasPrefix(out, "ERR") || strings.HasPrefix(out, "WRONGTYPE") {
		return "", domain.E(domain.CodeInternal, "redis-cli %s: %s", args[0], truncate([]byte(out)))
	}
	return out, nil
}

// Set stores a string value.
func (c *Cache) Set(ctx context.Context, key, value string) error {
	_, err := c.cli(ctx, "SET", key, value)
	return err
}

// Get reads a string value (ok false when absent).
func (c *Cache) Get(ctx context.Context, key string) (string, bool, error) {
	r, err := c.rt.Exec(ctx, c.l, c.in, []string{"redis-cli", "-h", "127.0.0.1", "--no-raw", "GET", key}, nil)
	if err != nil {
		return "", false, err
	}
	if r.ExitCode != 0 {
		return "", false, domain.E(domain.CodeInternal, "redis-cli GET: exit %d", r.ExitCode)
	}
	out := strings.TrimRight(string(r.Stdout), "\r\n")
	if out == "(nil)" {
		return "", false, nil
	}
	v, err := strconv.Unquote(out)
	if err != nil {
		return out, true, nil
	}
	return v, true, nil
}

// Keys lists the keys of a cache channel: the key equal to the channel name and every key under the
// "<channel>:" prefix.
func (c *Cache) Keys(ctx context.Context, channel string) ([]string, error) {
	out, err := c.cli(ctx, "--scan", "--pattern", globEscape(channel)+":*")
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, k := range strings.Split(out, "\n") {
		if k = strings.TrimRight(k, "\r"); k != "" {
			keys = append(keys, k)
		}
	}
	if n, err := c.cli(ctx, "EXISTS", channel); err == nil && n == "1" {
		keys = append(keys, channel)
	}
	return keys, nil
}

// Invalidate deletes every key of a cache channel (see Keys) and returns how many were deleted.
func (c *Cache) Invalidate(ctx context.Context, channel string) (int, error) {
	keys, err := c.Keys(ctx, channel)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for i := 0; i < len(keys); i += 100 {
		batch := keys[i:min(i+100, len(keys))]
		out, err := c.cli(ctx, append([]string{"DEL"}, batch...)...)
		if err != nil {
			return deleted, err
		}
		n, _ := strconv.Atoi(out)
		deleted += n
	}
	return deleted, nil
}

// globEscape escapes Redis glob metacharacters so a channel name matches literally.
func globEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`*?[]\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func truncate(b []byte) string {
	if len(b) > 300 {
		return string(b[:300])
	}
	return string(b)
}
