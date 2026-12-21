// Warehouse order import worker, revision v2 (fictional sample, Apache-2.0). Consumes
// OrderCreated.v1 events from the RabbitMQ queue orders.created and writes orders.shipping_status.
//
// Queue worker reference for the RolloutLab support matrix (RL-FR-12, RL-FR-16): duplicate
// deliveries are harmless (ON CONFLICT DO NOTHING), a failed write is requeued, never dropped.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	version   = "v2"
	queueName = "orders.created"
)

type orderCreated struct {
	ID  json.Number  `json:"id"`
	SKU string       `json:"sku"`
	Qty *json.Number `json:"qty"`
}

var errMalformed = errors.New("malformed event")

// consuming is true while the queue consumer is subscribed; /healthz reports it so the lab knows
// when the worker is ready (RL-FR-11).
var consuming atomic.Bool

func handle(ctx context.Context, dsn string, body []byte) error {
	var ev orderCreated
	if err := json.Unmarshal(body, &ev); err != nil || ev.SKU == "" {
		return errMalformed
	}
	id, err := ev.ID.Int64()
	if err != nil {
		return errMalformed
	}
	qty := int64(1)
	if ev.Qty != nil {
		if qty, err = ev.Qty.Int64(); err != nil || qty <= 0 {
			return errMalformed
		}
	}
	// One connection per event: the lab terminates sessions when it restores snapshots.
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(context.Background())
	_, err = c.Exec(ctx, "INSERT INTO orders (id, sku, qty, shipping_status) VALUES ($1, $2, $3, 'new') ON CONFLICT (id) DO NOTHING", id, ev.SKU, qty)
	return err
}

// consume runs until the connection or the context ends.
func consume(ctx context.Context, url, dsn string) error {
	conn, err := amqp.Dial(url)
	if err != nil {
		return err
	}
	defer conn.Close()
	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	if err := ch.Qos(8, 0, false); err != nil {
		return err
	}
	// Same arguments as the lab's queue declaration (durable, not auto-deleted).
	if _, err := ch.QueueDeclare(queueName, true, false, false, false, nil); err != nil {
		return err
	}
	msgs, err := ch.Consume(queueName, "warehouse-worker-"+version, false, false, false, false, nil)
	if err != nil {
		return err
	}
	consuming.Store(true)
	defer consuming.Store(false)
	for {
		select {
		case <-ctx.Done():
			return nil
		case d, ok := <-msgs:
			if !ok {
				return errors.New("delivery channel closed")
			}
			switch err := handle(ctx, dsn, d.Body); {
			case err == nil:
				_ = d.Ack(false)
			case errors.Is(err, errMalformed):
				log.Printf("drop malformed event %s", d.MessageId)
				_ = d.Nack(false, false)
			default:
				log.Printf("event %s: %v (requeued)", d.MessageId, err)
				_ = d.Nack(false, true)
				time.Sleep(200 * time.Millisecond)
			}
		}
	}
}

func main() {
	url, dsn := os.Getenv("AMQP_URL"), os.Getenv("DATABASE_URL")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !consuming.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"version":"` + version + `"}`))
	})
	health := &http.Server{Addr: ":8081", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := health.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	defer health.Close()
	for ctx.Err() == nil {
		if err := consume(ctx, url, dsn); err != nil {
			log.Printf("consumer: %v (reconnecting)", err)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
}
