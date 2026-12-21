package lab

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/workload"
)

type mgmtCall struct {
	Method, URI string
	Body        map[string]any
}

// fakeManagement is a RabbitMQ management API recording calls; queues do not exist until declared.
func fakeManagement(t *testing.T) (*httptest.Server, func() []mgmtCall) {
	var mu sync.Mutex
	var calls []mgmtCall
	declared := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		mu.Lock()
		calls = append(calls, mgmtCall{r.Method, r.RequestURI, body})
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.RequestURI, "/api/queues/"):
			if !declared[r.RequestURI] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte("{}"))
		case r.Method == http.MethodPut && strings.HasPrefix(r.RequestURI, "/api/queues/"):
			declared[r.RequestURI] = true
			w.WriteHeader(http.StatusCreated)
		case strings.HasSuffix(r.RequestURI, "/publish"):
			_, _ = w.Write([]byte(`{"routed": true}`))
		default:
			w.WriteHeader(http.StatusCreated)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []mgmtCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]mgmtCall(nil), calls...)
	}
}

func findCall(calls []mgmtCall, method, uri string) *mgmtCall {
	for i := range calls {
		if calls[i].Method == method && calls[i].URI == uri {
			return &calls[i]
		}
	}
	return nil
}

// RL-FR-16: a channel whose contracts declare a topic or fanout exchange gets the exchange, every
// reader queue and its binding declared; events are published to the exchange with the writer's
// routing key for their class; binary (Avro) payloads travel base64-encoded.
func TestRabbitTopicAndFanoutBindings(t *testing.T) {
	srv, calls := fakeManagement(t)
	in := &Instance{Name: "rl-x-queue", Engine: EngineRabbitMQ, Host: "rl-x-queue"}
	b := newBrokerAt(nil, &Lab{}, in, srv.Listener.Addr().String())
	b.SetRoutes(map[string]ChannelRoute{
		"orders": {Exchange: "orders-x", ExchangeType: "topic", RoutingKeys: map[string]string{"OrderCreated.v2": "orders.created.v2"},
			Bindings: []Binding{{Queue: "billing", Key: "orders.created.*"}, {Queue: "reporting", Key: "#"}}},
		"prices": {Exchange: "prices-x", ExchangeType: "fanout"},
	})
	ctx := context.Background()
	created, err := b.Ensure(ctx, "orders")
	if err != nil || !created {
		t.Fatalf("ensure %v %v", created, err)
	}
	got := calls()
	if c := findCall(got, http.MethodPut, "/api/exchanges/%2F/orders-x"); c == nil || c.Body["type"] != "topic" || c.Body["durable"] != true {
		t.Fatalf("exchange not declared: %+v", got)
	}
	for q, key := range map[string]string{"billing": "orders.created.*", "reporting": "#"} {
		if findCall(got, http.MethodPut, "/api/queues/%2F/"+q) == nil {
			t.Fatalf("queue %s not declared", q)
		}
		if c := findCall(got, http.MethodPost, "/api/bindings/%2F/e/orders-x/q/"+q); c == nil || c.Body["routing_key"] != key {
			t.Fatalf("binding of %s: %+v", q, c)
		}
	}
	if _, err := b.Ensure(ctx, "prices"); err != nil {
		t.Fatal(err)
	}
	if c := findCall(calls(), http.MethodPost, "/api/bindings/%2F/e/prices-x/q/prices"); c == nil || c.Body["routing_key"] != "" {
		t.Fatalf("fanout binds the channel queue without a key: %+v", c)
	}
	routed, err := b.Publish(ctx, "orders", workload.Event{ID: "rl-1-0", Class: "OrderCreated.v2", Body: []byte{0xC3, 0x01, 0x00}, ContentType: workload.ContentAvro})
	if err != nil || !routed {
		t.Fatalf("publish %v %v", routed, err)
	}
	c := findCall(calls(), http.MethodPost, "/api/exchanges/%2F/orders-x/publish")
	if c == nil || c.Body["routing_key"] != "orders.created.v2" || c.Body["payload_encoding"] != "base64" || c.Body["payload"] != "wwEA" {
		t.Fatalf("publish call %+v", c)
	}
	if props, _ := c.Body["properties"].(map[string]any); props["content_type"] != workload.ContentAvro || props["type"] != "OrderCreated.v2" {
		t.Fatalf("properties %+v", c.Body["properties"])
	}
	// A class without a declared routing key goes out with the channel name; channels without an
	// exchange use the default exchange.
	if _, err := b.Publish(ctx, "orders", workload.Event{ID: "rl-1-1", Class: "OrderCreated.v1", Body: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Publish(ctx, "plain", workload.Event{ID: "rl-1-2", Body: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	var v1, plain bool
	for _, c := range calls() {
		if c.URI == "/api/exchanges/%2F/orders-x/publish" && c.Body["routing_key"] == "orders" {
			v1 = true
		}
		if c.URI == "/api/exchanges/%2F/amq.default/publish" && c.Body["routing_key"] == "plain" && c.Body["payload_encoding"] == "string" {
			plain = true
		}
	}
	if !v1 || !plain {
		t.Fatalf("default routing keys: %+v", calls())
	}
}

// RL-FR-16: a channel's depth is the sum of the queues bound to it; a missing queue counts 0 and an
// unreadable depth stays -1.
func TestRabbitDepthSumsBoundQueues(t *testing.T) {
	l := &Lab{Instances: map[string]*Instance{"rl-x-queue": {Name: "rl-x-queue", Engine: EngineRabbitMQ, Host: "rl-x-queue"}}}
	rt := &execRuntime{out: map[string]string{"list_queues": "billing\t2\t0\nreporting\t1\t1\nplain\t4\t0\n"}}
	b := NewBroker(rt, l)
	b.SetRoutes(map[string]ChannelRoute{"orders": {Exchange: "orders-x", ExchangeType: "topic",
		Bindings: []Binding{{Queue: "billing", Key: "#"}, {Queue: "reporting", Key: "#"}, {Queue: "gone", Key: "#"}}}})
	got := b.Depths(context.Background(), []string{"orders", "plain"})
	if got["orders"] != 4 || got["plain"] != 4 {
		t.Fatalf("depths %v", got)
	}
	if b.Partitions() != nil || b.Engine() != EngineRabbitMQ {
		t.Fatal("RabbitMQ has no partitions")
	}
	rt.exit = 1
	if got := b.Depths(context.Background(), []string{"orders"}); got["orders"] != -1 {
		t.Fatalf("unreadable depth must be -1: %v", got)
	}
	var eb EventBroker = b
	_ = eb
}
