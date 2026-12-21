package workload

import (
	"bytes"
	"context"
	"testing"
	"time"
)

// slowPublisher records delivery order; the first event is slow so a concurrent runner would
// overtake it.
type slowPublisher struct {
	fakePublisher
}

func (s *slowPublisher) Publish(ctx context.Context, ch string, ev Event) (bool, error) {
	if ev.Seq == 0 {
		time.Sleep(30 * time.Millisecond)
	}
	return s.fakePublisher.Publish(ctx, ch, ev)
}

// RL-FR-16, RL-FR-18: events are delivered one at a time in plan order even with a concurrent
// runner, so delivery order (and out-of-order delivery) is exactly what the plan says.
func TestPublishesDeliveredInPlanOrder(t *testing.T) {
	w := eventWorkload()
	w.Schedule.Concurrency = 8
	reqs := Plan(w, 7, 1, PhaseMixed, nil, nil, 6)
	// The plan's order, with one adjacent pair swapped as the reorder fault does.
	reqs[2], reqs[3] = reqs[3], reqs[2]
	reqs[2].Reordered, reqs[3].Reordered = true, true
	pub := &slowPublisher{fakePublisher{routed: true}}
	r := NewRunner(w, func(string, string) []Target { return nil }, &Ledger{})
	r.Publisher = pub
	outs := r.Run(context.Background(), reqs)
	if len(pub.got) != len(reqs) {
		t.Fatalf("delivered %d of %d", len(pub.got), len(reqs))
	}
	for i, ev := range pub.got {
		if ev.Seq != reqs[i].Seq {
			t.Fatalf("delivery %d is seq %d, want %d (plan order)", i, ev.Seq, reqs[i].Seq)
		}
	}
	if outs[2].Detail != "delivered out of order" || outs[0].Detail != "" {
		t.Fatalf("outcome details %q %q", outs[2].Detail, outs[0].Detail)
	}
}

// RL-FR-16: the runner encodes each event with the class's codec (content type and record key
// travel with the event); a payload that cannot be encoded is UNSUPPORTED, never delivered.
func TestRunnerEncodesPerClass(t *testing.T) {
	w := eventWorkload()
	reqs := Plan(w, 7, 1, PhaseMixed, nil, nil, 2)
	e, err := NewAvroEncoding([]byte(`{"type": "record", "name": "OrderCreated", "fields": [{"name": "order_id", "type": "long"}, {"name": "sku", "type": "string"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	c := &Codecs{KeyFields: map[string]string{"orders.created": "order_id"}}
	c.SetAvro("orders.created", "OrderCreated.v1", e)
	pub := &fakePublisher{routed: true}
	r := NewRunner(w, func(string, string) []Target { return nil }, &Ledger{})
	r.Publisher, r.Codec = pub, c
	for _, o := range r.Run(context.Background(), reqs) {
		if o.Class != OK {
			t.Fatalf("outcome %+v", o)
		}
	}
	if len(pub.got) != 2 || pub.got[0].ContentType != ContentAvro || !bytes.HasPrefix(pub.got[0].Body, []byte{0xC3, 0x01}) || pub.got[0].Key == "" {
		t.Fatalf("encoded events %+v", pub.got)
	}
	// A corpus payload that does not fit the schema is refused.
	bad := reqs[0]
	bad.Body = map[string]any{"order_id": "not-a-number", "sku": "a"}
	bad.Corpus = true
	if o := r.Run(context.Background(), []Request{bad})[0]; o.Class != Unsupported {
		t.Fatalf("unencodable payload must be UNSUPPORTED: %+v", o)
	}
	if len(pub.got) != 2 {
		t.Fatalf("an unencodable event must not be delivered: %d", len(pub.got))
	}
}
