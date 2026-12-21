package inventory

import (
	"slices"
	"strings"
	"testing"
)

func routeKeys(s Surface) []string {
	var out []string
	for _, r := range s.Routes {
		out = append(out, r.Method+" "+r.Path)
	}
	slices.Sort(out)
	return out
}

func channelKeys(s Surface) []string {
	var out []string
	for _, c := range s.Channels {
		out = append(out, c.Direction+" "+c.Broker+" "+c.Channel)
	}
	slices.Sort(out)
	return out
}

// RL-FR-04, RL-FR-10: Go net/http routes (method patterns, plain paths, chi-style helpers) are
// recognised with path@commit:line provenance; a non-literal pattern is reported as dynamic.
func TestSurfaceGoNetHTTPRoutes(t *testing.T) {
	src := []byte(`package main

import "net/http"

const ordersPath = "/orders"

func routes(mux *http.ServeMux, r chiRouter, p string) {
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("POST "+ordersPath, createOrder)
	mux.HandleFunc("GET /orders/{id}", getOrder)
	mux.Handle("/metrics", metrics)
	r.Get("/items/{sku}", getItem)
	mux.HandleFunc(p, dyn)
}
`)
	s := ScanSurface(map[string][]byte{"cmd/api/main.go": src}, "0123456789abcdef")
	want := []string{"ANY /metrics", "GET /healthz", "GET /items/{sku}", "GET /orders/{id}"}
	if got := routeKeys(s); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
	for _, r := range s.Routes {
		if r.Framework != "go-net/http" && r.Framework != "go-router" {
			t.Fatalf("framework %q", r.Framework)
		}
		if r.Method == "GET" && r.Path == "/orders/{id}" && r.Ref != "cmd/api/main.go@0123456789ab:10" {
			t.Fatalf("provenance %q", r.Ref)
		}
	}
	// "POST "+ordersPath and the bare variable p are not literal patterns: dynamic, never guessed.
	if len(s.Dynamic) != 2 || !strings.HasPrefix(s.Dynamic[0], "cmd/api/main.go@0123456789ab:9") {
		t.Fatalf("dynamic %v", s.Dynamic)
	}
}

// RL-FR-04: NestJS controllers join the @Controller prefix with the method decorators; Express
// style app.get routes are recognised too.
func TestSurfaceNestJSRoutes(t *testing.T) {
	ctrl := []byte(`import { Body, Controller, Get, HttpCode, Param, Post } from '@nestjs/common';

@Controller('orders')
export class OrdersController {
  @Post()
  @HttpCode(201)
  create(@Body() body: OrderIn) {}

  @Get(':id')
  get(@Param('id') id: string) {}
}

@Controller()
export class HealthController {
  @Get('healthz')
  health() {}
}
`)
	express := []byte(`const app = express();
app.delete("/orders/:id", handler);
`)
	s := ScanSurface(map[string][]byte{"src/orders.controller.ts": ctrl, "src/legacy.js": express}, "c0ffee")
	want := []string{"DELETE /orders/:id", "GET /healthz", "GET /orders/:id", "POST /orders"}
	if got := routeKeys(s); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
	for _, r := range s.Routes {
		if r.Method == "POST" && (r.Framework != "nestjs" || r.Ref != "src/orders.controller.ts@c0ffee:5") {
			t.Fatalf("nest route %+v", r)
		}
	}
	if len(s.Dynamic) != 0 {
		t.Fatalf("dynamic %v", s.Dynamic)
	}
}

// RL-FR-04: FastAPI decorators keep working; an APIRouter prefix is not resolved and is reported.
func TestSurfaceFastAPIRoutes(t *testing.T) {
	app := []byte(`app = FastAPI()

@app.get("/healthz")
def healthz(): ...

@app.post("/orders", status_code=201)
def create(): ...
`)
	router := []byte(`router = APIRouter(prefix="/v2")

@router.get("/orders/{order_id}")
def get(): ...
`)
	s := ScanSurface(map[string][]byte{"app.py": app, "api/router.py": router}, "abc")
	want := []string{"GET /healthz", "GET /orders/{order_id}", "POST /orders"}
	if got := routeKeys(s); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
	if len(s.Dynamic) != 1 || !strings.Contains(s.Dynamic[0], "router prefix") {
		t.Fatalf("an unresolved router prefix must be reported: %v", s.Dynamic)
	}
}

// RL-FR-04, RL-FR-16: RabbitMQ and Kafka producers/consumers in Go, TypeScript and Python are
// recognised (literal names and same-file constants); a non-default exchange and unresolved names
// are dynamic.
func TestSurfaceMessaging(t *testing.T) {
	goSrc := []byte(`package main

import (
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/segmentio/kafka-go"
)

const queueName = "orders.created"

func run(ch *amqp.Channel, name string) {
	ch.QueueDeclare(queueName, true, false, false, false, nil)
	msgs, _ := ch.Consume(queueName, "", false, false, false, false, nil)
	ch.PublishWithContext(ctx, "", "orders.shipped", false, false, amqp.Publishing{})
	ch.PublishWithContext(ctx, "events", "orders.archived", false, false, amqp.Publishing{})
	ch.Consume(name, "", false, false, false, false, nil)
	w := &kafka.Writer{Addr: kafka.TCP("k:9092"), Topic: "orders.v1"}
	r := kafka.NewReader(kafka.ReaderConfig{Brokers: []string{"k:9092"}, Topic: "payments.v1"})
}
`)
	tsSrc := []byte(`import * as amqp from 'amqplib';
import { Kafka } from 'kafkajs';
const QUEUE = 'invoices.created';
await ch.sendToQueue(QUEUE, Buffer.from('{}'));
await ch.consume('invoices.retry', onMsg);
await producer.send({ topic: 'ledger.v1', messages: [] });
await consumer.subscribe({ topic: 'refunds.v1' });
`)
	nestSrc := []byte(`import { EventPattern, ClientProxy } from '@nestjs/microservices';
export class Handler {
  constructor(private readonly client: ClientProxy) {}
  @EventPattern('stock.reserved')
  onReserved() { this.client.emit('stock.released', {}); }
}
`)
	pySrc := []byte(`import pika
ch.basic_publish(exchange="", routing_key="mail.queued", body=b"{}")
ch.basic_consume(queue="mail.sent", on_message_callback=cb)
`)
	s := ScanSurface(map[string][]byte{"worker/main.go": goSrc, "src/billing.ts": tsSrc, "src/handler.ts": nestSrc, "mailer.py": pySrc}, "feedbeef")
	want := []string{
		"consume kafka payments.v1", "consume kafka refunds.v1",
		"consume nestjs stock.reserved",
		"consume rabbitmq invoices.retry", "consume rabbitmq mail.sent", "consume rabbitmq orders.created",
		"produce kafka ledger.v1", "produce kafka orders.v1",
		"produce nestjs stock.released",
		"produce rabbitmq invoices.created", "produce rabbitmq mail.queued", "produce rabbitmq orders.archived", "produce rabbitmq orders.shipped",
	}
	if got := channelKeys(s); !slices.Equal(got, want) {
		t.Fatalf("channels\n got %v\nwant %v", got, want)
	}
	var exch, unresolved bool
	for _, d := range s.Dynamic {
		exch = exch || strings.Contains(d, "exchange events")
		unresolved = unresolved || strings.HasPrefix(d, "worker/main.go@feedbeef:15")
	}
	if !exch || !unresolved || len(s.Dynamic) != 2 {
		t.Fatalf("dynamic %v", s.Dynamic)
	}
	for _, c := range s.Channels {
		if c.Channel == "orders.created" && c.Ref != "worker/main.go@feedbeef:12" {
			t.Fatalf("consume provenance %q", c.Ref)
		}
	}
}

// RL-FR-04, RL-FR-16: franz-go (kgo) consumers and producers are recognised: ConsumeTopics lists,
// record and default produce topics, literal or same-file constants; an unresolved topic is dynamic.
func TestSurfaceFranzGoKafka(t *testing.T) {
	src := []byte(`package main

import "github.com/twmb/franz-go/pkg/kgo"

const topic = "orders.created"

func run(other string) {
	cl, _ := kgo.NewClient(kgo.ConsumerGroup("warehouse-worker"), kgo.ConsumeTopics(topic, "orders.retry"), kgo.DefaultProduceTopic("orders.audit"))
	cl.ProduceSync(ctx, &kgo.Record{Key: []byte("1"), Topic: "orders.imported", Value: nil})
	kgo.NewClient(kgo.ConsumeTopics(other))
}
`)
	s := ScanSurface(map[string][]byte{"worker/main.go": src}, "feedbeef")
	want := []string{"consume kafka orders.created", "consume kafka orders.retry", "produce kafka orders.audit", "produce kafka orders.imported"}
	if got := channelKeys(s); !slices.Equal(got, want) {
		t.Fatalf("channels\n got %v\nwant %v", got, want)
	}
	if len(s.Dynamic) != 1 || !strings.HasPrefix(s.Dynamic[0], "worker/main.go@feedbeef:10") {
		t.Fatalf("dynamic %v", s.Dynamic)
	}
	for _, c := range s.Channels {
		if c.Channel == "orders.created" && c.Ref != "worker/main.go@feedbeef:8" {
			t.Fatalf("consume provenance %q", c.Ref)
		}
	}
	// Without a franz-go or kafka import nothing is recognised.
	if s := ScanSurface(map[string][]byte{"x.go": []byte("package x\nfunc f() { ConsumeTopics(\"a\") }\n")}, "c"); len(s.Channels) != 0 {
		t.Fatalf("unrelated call recognised: %+v", s.Channels)
	}
}

// RL-FR-04: messaging calls are only recognised in files that import a messaging client, so an
// unrelated .publish or .send is not mistaken for a producer.
func TestSurfaceIgnoresUnrelatedCalls(t *testing.T) {
	src := []byte(`const bus = new EventEmitter();
bus.publish('x', 'y');
res.send('ok');
client.emit('z');
`)
	s := ScanSurface(map[string][]byte{"src/a.ts": src, "README.md": []byte("mux.HandleFunc(\"GET /x\", h)")}, "1")
	if len(s.Channels) != 0 || len(s.Routes) != 0 || len(s.Dynamic) != 0 {
		t.Fatalf("%+v", s)
	}
}

// RL-FR-04: route comparison ignores path parameter names and a trailing slash.
func TestNormalizeRoutePath(t *testing.T) {
	for in, want := range map[string]string{
		"/orders/{order_id}": "/orders/{}", "/orders/:id": "/orders/{}", "/orders/{id}/": "/orders/{}",
		"/": "/", "orders": "/orders", "/a/{b...}": "/a/{}",
	} {
		if got := NormalizeRoutePath(in); got != want {
			t.Fatalf("%s: %s, want %s", in, got, want)
		}
	}
}
