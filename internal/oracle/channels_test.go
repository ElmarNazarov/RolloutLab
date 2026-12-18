package oracle

import (
	"context"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

func expectInv(kind string, args map[string]any) releases.Invariant {
	return releases.Invariant{ID: kind + "-inv", Expect: map[string]map[string]any{kind: args}}
}

func rawRead(seq, step, ackStep int, class string) workload.Outcome {
	o := workload.Outcome{Class: class, AckStep: ackStep}
	o.Seq, o.Step, o.LedgerRef = seq, step, "id"
	return o
}

// RL-FR-23: a main-run read-after-write window passes only on reads of writes acknowledged before
// the window started; reads compared against a write acknowledged in the same window are no
// evidence (they would pass on the replica's own fresh write), but their violations still fail.
func TestReadAfterWriteNeedsEarlierWindowWrites(t *testing.T) {
	i := expectInv("readAfterWrite", map[string]any{"fields": []any{"qty"}})
	ctx := context.Background()
	// Only same-window reads: no evidence, sparse INCONCLUSIVE, never PASS.
	r := Evaluate(ctx, i, Observations{Phase: "mixed", Step: 2, Outcomes: []workload.Outcome{rawRead(0, 2, 2, workload.OK), rawRead(1, 2, 2, workload.OK)}})
	if r.Status != Inconclusive || !r.Sparse {
		t.Fatalf("same-window reads must not pass: %+v", r)
	}
	// A same-window violation still fails.
	r = Evaluate(ctx, i, Observations{Phase: "mixed", Step: 2, Outcomes: []workload.Outcome{rawRead(0, 2, 2, workload.Mismatch), rawRead(1, 2, 1, workload.OK)}})
	if r.Status != Fail {
		t.Fatalf("same-window mismatch must fail: %+v", r)
	}
	// Reads of earlier-window writes are evidence.
	r = Evaluate(ctx, i, Observations{Phase: "mixed", Step: 2, Outcomes: []workload.Outcome{rawRead(0, 2, 1, workload.OK), rawRead(1, 2, 2, workload.OK)}})
	if r.Status != Pass || r.Observed["reads"] != 1 || r.Observed["sameWindow"] != 1 {
		t.Fatalf("earlier-window read must pass and be counted alone: %+v", r)
	}
	// A read whose compared ack is unknown (AckStep -1: no ledger entry found) is no evidence.
	r = Evaluate(ctx, i, Observations{Phase: "final", Step: 3, Outcomes: []workload.Outcome{rawRead(0, 3, -1, workload.OK)}})
	if r.Status != Inconclusive {
		t.Fatalf("read without a known earlier ack must not pass: %+v", r)
	}
	// A lost ack (404) is a violation whatever window wrote it.
	r = Evaluate(ctx, i, Observations{Phase: "final", Step: 3, Outcomes: []workload.Outcome{rawRead(0, 3, 1, workload.OK), rawRead(1, 3, -1, workload.LostAck)}})
	if r.Status != Fail {
		t.Fatalf("lost ack must fail: %+v", r)
	}
}

// RL-FR-16, RL-FR-21: queue lag is judged on the broker's observed pending events after the
// window settled; no broker observation is INCONCLUSIVE, never PASS.
func TestQueueLag(t *testing.T) {
	i := expectInv("queueLag", map[string]any{"max": float64(0)})
	ctx := context.Background()
	if r := Evaluate(ctx, i, Observations{Phase: "mixed"}); r.Status != Inconclusive {
		t.Fatalf("no broker observation must be INCONCLUSIVE: %+v", r)
	}
	if r := Evaluate(ctx, i, Observations{Phase: "mixed", Pending: map[string]int{}}); r.Status != Inconclusive {
		t.Fatalf("no observed channel must be INCONCLUSIVE: %+v", r)
	}
	r := Evaluate(ctx, i, Observations{Phase: "mixed", Pending: map[string]int{"orders": 0, "audit": 3}})
	if r.Status != Fail || !strings.Contains(r.Detail, "audit") {
		t.Fatalf("pending events above max must fail naming the channel: %+v", r)
	}
	if r := Evaluate(ctx, i, Observations{Phase: "mixed", Pending: map[string]int{"orders": 0}}); r.Status != Pass {
		t.Fatalf("drained channel must pass: %+v", r)
	}
	// A channel whose depth could not be read is INCONCLUSIVE (negative depth marks it).
	if r := Evaluate(ctx, i, Observations{Phase: "mixed", Pending: map[string]int{"orders": -1}}); r.Status != Inconclusive {
		t.Fatalf("unreadable depth must be INCONCLUSIVE: %+v", r)
	}
}

// RL-FR-16, RL-FR-20: an acknowledged (routed) event whose effect is missing fails only once its
// channel drained; while the event is still pending in the broker the check is INCONCLUSIVE.
func TestAckedPresentPendingEvents(t *testing.T) {
	i := expectInv("ackedPresent", map[string]any{"table": "orders", "key": "id"})
	ctx := context.Background()
	ledger := []workload.Ack{{ID: "1", Table: "orders"}, {ID: "2", Table: "orders", Channel: "orders.created"}}
	db := &fakeDB{rows: [][]any{{"1"}}}
	r := Evaluate(ctx, i, Observations{Ledger: ledger, DB: db, Pending: map[string]int{"orders.created": 4}})
	if r.Status != Inconclusive {
		t.Fatalf("missing effect of a pending event must be INCONCLUSIVE: %+v", r)
	}
	r = Evaluate(ctx, i, Observations{Ledger: ledger, DB: db, Pending: map[string]int{"orders.created": 0}})
	if r.Status != Fail {
		t.Fatalf("missing effect of a drained channel must fail: %+v", r)
	}
	// Without a broker observation the event's effect is judged like any acknowledged write.
	r = Evaluate(ctx, i, Observations{Ledger: ledger, DB: db})
	if r.Status != Fail {
		t.Fatalf("missing effect without pending observation must fail: %+v", r)
	}
	// A missing HTTP write fails even while some channel is pending.
	r = Evaluate(ctx, i, Observations{Ledger: []workload.Ack{{ID: "9", Table: "orders"}}, DB: &fakeDB{}, Pending: map[string]int{"orders.created": 4}})
	if r.Status != Fail {
		t.Fatalf("missing http write must fail: %+v", r)
	}
}
