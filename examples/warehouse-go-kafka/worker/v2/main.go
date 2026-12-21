// Warehouse order import worker, revision v2 (fictional sample, Apache-2.0). Consumes
// OrderCreated.v1 events (JSON) from the Kafka topic orders.created in the consumer group
// warehouse-worker and writes orders.shipping_status.
//
// Kafka worker reference for the RolloutLab support matrix (RL-FR-12, RL-FR-16): offsets are
// committed only after an event is stored, so a restart or a new revision resumes where the group
// left off; duplicate deliveries are harmless (ON CONFLICT DO NOTHING); a failed write is retried,
// never skipped; a malformed event is logged and skipped.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	version = "v2"
	topic   = "orders.created"
	group   = "warehouse-worker"
	// partitions matches the event contract (orders-events-v2.yaml).
	partitions = 3
)

type orderCreated struct {
	ID  json.Number  `json:"id"`
	SKU string       `json:"sku"`
	Qty *json.Number `json:"qty"`
}

var errMalformed = errors.New("malformed event")

// assigned is true while the group has assigned partitions to this worker; /healthz reports it so
// the lab knows when the worker is ready (RL-FR-11).
var assigned atomic.Bool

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

// ensureTopic creates the topic with the contract's partition count when it does not exist, as the
// RabbitMQ worker declares its queue, so the worker can join its group before any event arrives.
func ensureTopic(ctx context.Context, cl *kgo.Client) error {
	res, err := kadm.NewClient(cl).CreateTopics(ctx, partitions, 1, nil, topic)
	if err != nil {
		return err
	}
	if r, ok := res[topic]; ok && r.Err != nil && !errors.Is(r.Err, kerr.TopicAlreadyExists) {
		return r.Err
	}
	return nil
}

// store retries a record until it is stored, found malformed or the context ends.
func store(ctx context.Context, dsn string, r *kgo.Record) error {
	for {
		err := handle(ctx, dsn, r.Value)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, errMalformed):
			log.Printf("skip malformed event at %s/%d@%d", r.Topic, r.Partition, r.Offset)
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		}
		log.Printf("event at %s/%d@%d: %v (retrying)", r.Topic, r.Partition, r.Offset, err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// consume runs until the context ends or the client fails.
func consume(ctx context.Context, brokers []string, dsn string) error {
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID("warehouse-worker-"+version),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.MetadataMaxAge(5*time.Second),
		kgo.OnPartitionsAssigned(func(context.Context, *kgo.Client, map[string][]int32) { assigned.Store(true) }),
		kgo.OnPartitionsRevoked(func(context.Context, *kgo.Client, map[string][]int32) { assigned.Store(false) }),
		kgo.OnPartitionsLost(func(context.Context, *kgo.Client, map[string][]int32) { assigned.Store(false) }),
	)
	if err != nil {
		return err
	}
	// Close leaves the group, so the next revision is assigned the partitions at once.
	defer cl.Close()
	defer assigned.Store(false)
	if err := ensureTopic(ctx, cl); err != nil {
		return err
	}
	for {
		fs := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if errs := fs.Errors(); len(errs) > 0 {
			for _, e := range errs {
				log.Printf("fetch %s/%d: %v", e.Topic, e.Partition, e.Err)
			}
		}
		var failed error
		fs.EachRecord(func(r *kgo.Record) {
			if failed != nil {
				return
			}
			if err := store(ctx, dsn, r); err != nil {
				failed = err
				return
			}
			// Commit after the write: the group's offset never passes an event that is not stored.
			if err := cl.CommitRecords(ctx, r); err != nil {
				failed = err
			}
		})
		if failed != nil {
			if ctx.Err() != nil {
				return nil
			}
			return failed
		}
	}
}

func main() {
	brokers, dsn := strings.Split(os.Getenv("KAFKA_BROKERS"), ","), os.Getenv("DATABASE_URL")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !assigned.Load() {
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
		if err := consume(ctx, brokers, dsn); err != nil {
			log.Printf("consumer: %v (reconnecting)", err)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
}
