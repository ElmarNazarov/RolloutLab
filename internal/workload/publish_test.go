package workload

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

type fakePublisher struct {
	mu     sync.Mutex
	got    []Event
	routed bool
	err    error
}

func (f *fakePublisher) Publish(_ context.Context, ch string, ev Event) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, ev)
	return f.routed, f.err
}

func eventWorkload() *releases.Workload {
	return &releases.Workload{ID: "ev", Seed: 1, Schedule: releases.WorkloadSchedule{PerStep: 4, Concurrency: 1},
		Actors: []releases.WorkloadActor{{ID: "producer", Target: "orders", Actions: []releases.WorkloadAction{{
			ID: "created-v1", Kind: "publish", Channel: "orders.created", EventClass: "OrderCreated.v1",
			Payload: map[string]string{"order_id": "$int:1|1000000", "sku": "$pick:a|b"},
			Ack:     &releases.WorkloadAck{IDField: "order_id", Table: "orders", Fields: []string{"sku"}},
		}}}}}
}

// RL-FR-16, RL-T-15: publish actions materialise their payload deterministically and carry the
// channel and event class.
func TestPlanPublishPayload(t *testing.T) {
	w := eventWorkload()
	a := Plan(w, 7, 1, PhaseMixed, nil, nil, 0)
	b := Plan(w, 7, 1, PhaseMixed, nil, nil, 0)
	if len(a) != 4 {
		t.Fatalf("planned %d", len(a))
	}
	for i := range a {
		if a[i].Kind != "publish" || a[i].Channel != "orders.created" || a[i].EventClass != "OrderCreated.v1" {
			t.Fatalf("request %+v", a[i])
		}
		if a[i].Body["order_id"] == nil || a[i].Body["order_id"] != b[i].Body["order_id"] {
			t.Fatalf("payload not deterministic: %v vs %v", a[i].Body, b[i].Body)
		}
	}
}

// RL-FR-16, RL-T-15: a routed event is acknowledged with its channel; a duplicate delivery publishes
// the same message id twice; an unrouted event or a broker error is a transport error; without a
// broker publish actions are UNSUPPORTED (never OK).
func TestRunnerPublishes(t *testing.T) {
	w := eventWorkload()
	reqs := Plan(w, 7, 2, PhaseMixed, nil, nil, 2)
	reqs[1].Duplicate = true
	led := &Ledger{}
	pub := &fakePublisher{routed: true}
	r := NewRunner(w, func(string, string) []Target { return nil }, led)
	r.Publisher = pub
	outs := r.Run(context.Background(), reqs)
	for _, o := range outs {
		if o.Class != OK {
			t.Fatalf("outcome %+v", o)
		}
	}
	if len(pub.got) != 3 || pub.got[1].ID != pub.got[2].ID || pub.got[0].ID == pub.got[1].ID {
		t.Fatalf("deliveries %+v", pub.got)
	}
	if pub.got[0].Class != "OrderCreated.v1" {
		t.Fatalf("class %q", pub.got[0].Class)
	}
	var body map[string]any
	if err := json.Unmarshal(pub.got[0].Body, &body); err != nil || body["sku"] == nil {
		t.Fatalf("body %s: %v", pub.got[0].Body, err)
	}
	acks := led.Snapshot()
	if len(acks) != 2 || acks[0].Channel != "orders.created" || acks[0].Table != "orders" || acks[0].Step != 2 {
		t.Fatalf("acks %+v", acks)
	}
	pub.routed = false
	if o := r.Run(context.Background(), reqs[:1])[0]; o.Class != Transport {
		t.Fatalf("unrouted event must be a transport error: %+v", o)
	}
	pub.routed, pub.err = true, errors.New("connection refused")
	if o := r.Run(context.Background(), reqs[:1])[0]; o.Class != Transport {
		t.Fatalf("broker error must be a transport error: %+v", o)
	}
	r.Publisher = nil
	if o := r.Run(context.Background(), reqs[:1])[0]; o.Class != Unsupported {
		t.Fatalf("no broker must be UNSUPPORTED: %+v", o)
	}
}

// RL-FR-23: a read records the step of the ledger entry it was compared against (-1 when none),
// so the oracle can refuse same-window reads as evidence.
func TestRunnerRecordsAckStep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 5, "qty": 3})
	}))
	defer srv.Close()
	wl := &releases.Workload{Schedule: releases.WorkloadSchedule{PerStep: 1}, Actors: []releases.WorkloadActor{{ID: "a", Target: "api",
		Actions: []releases.WorkloadAction{{ID: "get", Kind: "http", Method: "GET", Path: "/orders/$ledger.id", ExpectStatus: []int{200}, Compare: []string{"qty"}}}}}}
	led := &Ledger{}
	led.Add(Ack{ID: "5", Fields: map[string]any{"qty": 3}, Step: 1})
	r := NewRunner(wl, func(string, string) []Target { return []Target{{Service: "api", BaseURL: srv.URL}} }, led)
	reqs := Plan(wl, 1, 3, PhaseFinal, nil, led.Snapshot(), 1)
	o := r.Run(context.Background(), reqs)[0]
	if o.Class != OK || o.AckStep != 1 {
		t.Fatalf("outcome %+v", o)
	}
	led.Drop(func(Ack) bool { return true })
	o = r.Run(context.Background(), reqs)[0]
	if o.AckStep != -1 {
		t.Fatalf("missing ledger entry must record -1: %+v", o)
	}
}
