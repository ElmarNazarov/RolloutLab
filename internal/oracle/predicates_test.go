package oracle

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/workload"
)

func latencies(class string, ms ...int64) []workload.Outcome {
	var o []workload.Outcome
	for i, l := range ms {
		x := workload.Outcome{Class: class, LatencyMs: l}
		x.Seq = i
		o = append(o, x)
	}
	return o
}

func spread(n int, base int64) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = base + int64(i)
	}
	return out
}

// RL-FR-20, RL-FR-21: p95 latency needs at least 20 successful samples (fewer is a sparse
// INCONCLUSIVE), uses the nearest-rank p95, ignores failed and skipped actions and fails above max.
func TestP95Latency(t *testing.T) {
	ctx := context.Background()
	i := expectInv("p95LatencyMs", map[string]any{"max": float64(100)})
	few := append(latencies(workload.OK, spread(19, 10)...), latencies(workload.ServerError, spread(30, 5000)...)...)
	if r := Evaluate(ctx, i, Observations{Outcomes: few}); r.Status != Inconclusive || !r.Sparse {
		t.Fatalf("19 samples: %+v", r)
	}
	// 20 samples 10..29 plus slow skipped/failed actions that must not count: p95 = 28.
	obs := append(latencies(workload.OK, spread(10, 10)...), latencies(workload.Intentional, spread(10, 20)...)...)
	obs = append(obs, latencies(workload.Skipped, 9999)...)
	obs = append(obs, latencies(workload.Transport, 9999)...)
	r := Evaluate(ctx, i, Observations{Outcomes: obs})
	if r.Status != Pass || r.Observed["p95Ms"] != float64(28) || r.Observed["samples"] != 20 {
		t.Fatalf("p95 within budget: %+v", r)
	}
	slow := latencies(workload.OK, append(spread(18, 10), 500, 600)...)
	if r := Evaluate(ctx, i, Observations{Outcomes: slow}); r.Status != Fail || !strings.Contains(r.Detail, "p95 500ms > 100ms") {
		t.Fatalf("slow tail: %+v", r)
	}
}

// RL-FR-20: readiness fails when any service dipped below the minimum; no observation is
// INCONCLUSIVE, never PASS.
func TestReadyReplicas(t *testing.T) {
	ctx := context.Background()
	i := expectInv("readyReplicas", map[string]any{"min": 2})
	if r := Evaluate(ctx, i, Observations{}); r.Status != Inconclusive {
		t.Fatalf("no observation: %+v", r)
	}
	if r := Evaluate(ctx, i, Observations{ReadyReplicas: map[string]int{"api": 2, "worker": 3}}); r.Status != Pass {
		t.Fatalf("held: %+v", r)
	}
	r := Evaluate(ctx, i, Observations{ReadyReplicas: map[string]int{"api": 1}})
	if r.Status != Fail || !strings.Contains(r.Detail, "api had 1 ready replicas (< 2)") {
		t.Fatalf("dip: %+v", r)
	}
}

// RL-FR-20, RL-NFR-12: the SQL predicates quote every identifier (a hostile name cannot change the
// query), count violations, and are INCONCLUSIVE without a database or when the query fails.
func TestSQLPredicates(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		kind  string
		args  map[string]any
		query string
	}{
		{"unique", map[string]any{"table": "orders", "columns": []any{"tenant", "ref"}},
			`SELECT count(*) FROM (SELECT 1 FROM "orders" GROUP BY "tenant", "ref" HAVING count(*) > 1) d`},
		{"noDuplicateEffects", map[string]any{"table": "payments", "key": "idempotency_key"},
			`SELECT count(*) FROM (SELECT 1 FROM "payments" GROUP BY "idempotency_key" HAVING count(*) > 1) d`},
		{"noOrphans", map[string]any{"table": "items", "column": "order_id", "refTable": "orders", "refColumn": "id"},
			`SELECT count(*) FROM "items" c WHERE c."order_id" IS NOT NULL AND NOT EXISTS (SELECT 1 FROM "orders" p WHERE p."id" = c."order_id")`},
		{"notNull", map[string]any{"table": `o"; DROP TABLE x; --`, "column": "c"},
			`SELECT count(*) FROM "o""; DROP TABLE x; --" WHERE "c" IS NULL`},
	} {
		i := expectInv(tc.kind, tc.args)
		db := &fakeDB{rows: [][]any{{int64(0)}}}
		r := Evaluate(ctx, i, Observations{DB: db})
		if r.Status != Pass || db.query != tc.query || r.Kind != tc.kind {
			t.Fatalf("%s: %+v\n got  %s\n want %s", tc.kind, r, db.query, tc.query)
		}
		db.rows = [][]any{{int32(3)}}
		if r := Evaluate(ctx, i, Observations{DB: db}); r.Status != Fail || r.Observed["count"] != int64(3) || !strings.HasPrefix(r.Detail, "3 ") {
			t.Fatalf("%s violations: %+v", tc.kind, r)
		}
		if r := Evaluate(ctx, i, Observations{}); r.Status != Inconclusive {
			t.Fatalf("%s without db: %+v", tc.kind, r)
		}
		if r := Evaluate(ctx, i, Observations{DB: &fakeDB{err: errors.New("relation does not exist")}}); r.Status != Inconclusive || !strings.Contains(r.Detail, "relation does not exist") {
			t.Fatalf("%s query error: %+v", tc.kind, r)
		}
		if r := Evaluate(ctx, i, Observations{DB: &fakeDB{rows: [][]any{{1}, {2}}}}); r.Status != Inconclusive {
			t.Fatalf("%s two rows: %+v", tc.kind, r)
		}
	}
}

// RL-FR-20, RL-FR-21: counts arrive in the driver's type (int64, int32, int, float64, decimal text
// as string or []byte); all read as the same count. Anything else is not a count: the predicate is
// INCONCLUSIVE, never a PASS on a value that merely failed to parse as a violation count.
func TestToInt(t *testing.T) {
	for _, v := range []any{int64(7), int32(7), 7, float64(7), "7", " 7\n", []byte("7")} {
		if got, ok := toInt(v); !ok || got != 7 {
			t.Errorf("%T %v -> %d %v", v, v, got, ok)
		}
	}
	for _, v := range []any{"not a number", nil, []byte("3 rows"), true} {
		if _, ok := toInt(v); ok {
			t.Errorf("%T %v read as a count", v, v)
		}
	}
	i := expectInv("notNull", map[string]any{"table": "orders", "column": "c"})
	for _, v := range []any{nil, []byte("n/a"), "x"} {
		if r := Evaluate(context.Background(), i, Observations{DB: &fakeDB{rows: [][]any{{v}}}}); r.Status != Inconclusive {
			t.Errorf("count %v: %+v", v, r)
		}
	}
	if r := Evaluate(context.Background(), i, Observations{DB: &fakeDB{rows: [][]any{{[]byte("2")}}}}); r.Status != Fail {
		t.Errorf("text count 2 must fail: %+v", r)
	}
}

// RL-FR-20: an approved scalar query passes only on the exact expected value; a missing database,
// a failed query or a non-scalar answer is INCONCLUSIVE.
func TestSQLScalar(t *testing.T) {
	ctx := context.Background()
	i := expectInv("sqlScalar", map[string]any{"query": "SELECT count(*) FROM orders WHERE total < 0", "equals": 0})
	db := &fakeDB{rows: [][]any{{int64(0)}}}
	if r := Evaluate(ctx, i, Observations{DB: db}); r.Status != Pass || db.query != "SELECT count(*) FROM orders WHERE total < 0" {
		t.Fatalf("match: %+v %s", r, db.query)
	}
	if r := Evaluate(ctx, i, Observations{DB: &fakeDB{rows: [][]any{{int64(4)}}}}); r.Status != Fail || r.Detail != "got 4, want 0" {
		t.Fatalf("mismatch: %+v", r)
	}
	for name, o := range map[string]Observations{
		"no db":    {},
		"error":    {DB: &fakeDB{err: errors.New("boom")}},
		"no rows":  {DB: &fakeDB{}},
		"two cols": {DB: &fakeDB{rows: [][]any{{1, 2}}}},
		"two rows": {DB: &fakeDB{rows: [][]any{{1}, {2}}}},
	} {
		if r := Evaluate(ctx, i, o); r.Status != Inconclusive {
			t.Fatalf("%s: %+v", name, r)
		}
	}
}

// RL-FR-21: an observation kind this runtime cannot evaluate is INCONCLUSIVE, never PASS.
func TestUnsupportedObservationIsInconclusive(t *testing.T) {
	r := Evaluate(context.Background(), expectInv("traceSpanCount", map[string]any{}), Observations{})
	if r.Status != Inconclusive || !strings.Contains(r.Detail, "traceSpanCount is not supported") {
		t.Fatalf("%+v", r)
	}
}

// RL-FR-20: numeric thresholds decoded from JSON (float64) or set in code (int, int64) mean the
// same; anything else is 0, the strictest bound.
func TestNumericArgs(t *testing.T) {
	for _, v := range []any{float64(3), 3, int64(3)} {
		if num(map[string]any{"max": v}, "max") != 3 {
			t.Errorf("%T", v)
		}
	}
	if num(map[string]any{"max": "3"}, "max") != 0 || num(map[string]any{}, "max") != 0 {
		t.Error("non-numeric threshold must be 0")
	}
	// An int max from code must not loosen the error-rate bound.
	i := expectInv("errorRate", map[string]any{"max": 0})
	if r := Evaluate(context.Background(), i, Observations{Outcomes: outs("ok", "server-error")}); r.Status != Fail {
		t.Fatalf("%+v", r)
	}
	i = expectInv("errorRate", map[string]any{"max": 0, "intentionalStatuses": []any{500}})
	if r := Evaluate(context.Background(), i, Observations{Outcomes: outs("ok", "server-error")}); r.Status != Pass {
		t.Fatalf("declared intentional 500: %+v", r)
	}
}

// RL-FR-16, RL-FR-21: an acknowledged event whose effect is absent while its channel still holds
// events is pending (INCONCLUSIVE), not lost; once the channel drained it is missing (FAIL). A
// failed query and a missing database stay INCONCLUSIVE.
func TestAckedPresentPendingChannel(t *testing.T) {
	ctx := context.Background()
	i := expectInv("ackedPresent", map[string]any{"table": "orders", "key": "id"})
	acks := []workload.Ack{{ID: "1", Seq: 0}, {ID: "2", Seq: 1, Channel: "orders.created"}}
	db := &fakeDB{rows: [][]any{{"1"}}}
	r := Evaluate(ctx, i, Observations{Ledger: acks, DB: db, Pending: map[string]int{"orders.created": 4}})
	if r.Status != Inconclusive || r.Observed["pending"] != 1 || !strings.Contains(r.Evidence[0], "pending ids: 2") {
		t.Fatalf("pending: %+v", r)
	}
	// Unreadable depth (-1) is still not proof of loss.
	if r := Evaluate(ctx, i, Observations{Ledger: acks, DB: db, Pending: map[string]int{"orders.created": -1}}); r.Status != Inconclusive {
		t.Fatalf("unknown depth: %+v", r)
	}
	if r := Evaluate(ctx, i, Observations{Ledger: acks, DB: db, Pending: map[string]int{"orders.created": 0}}); r.Status != Fail {
		t.Fatalf("drained: %+v", r)
	}
	if r := Evaluate(ctx, i, Observations{Ledger: acks, DB: db}); r.Status != Fail {
		t.Fatalf("no broker observation: %+v", r)
	}
	if r := Evaluate(ctx, i, Observations{Ledger: acks}); r.Status != Inconclusive {
		t.Fatalf("no db: %+v", r)
	}
	if r := Evaluate(ctx, i, Observations{Ledger: acks, DB: &fakeDB{err: errors.New("timeout")}}); r.Status != Inconclusive || !strings.Contains(r.Detail, "query failed: timeout") {
		t.Fatalf("query error: %+v", r)
	}
	// Duplicate acks of one id are checked once.
	dup := []workload.Ack{{ID: "1", Seq: 0}, {ID: "1", Seq: 1}}
	if r := Evaluate(ctx, i, Observations{Ledger: dup, DB: db}); r.Status != Pass || r.Observed["acked"] != 1 {
		t.Fatalf("duplicate acks: %+v", r)
	}
}

// RL-FR-20: the PostgreSQL ack query binds the ids as one parameter, never inline.
func TestAckedRowsPostgresBindsIDs(t *testing.T) {
	db := &argsDB{}
	if _, err := ackedRows(context.Background(), db, "orders", "id", []string{"1'; DROP TABLE orders; --"}); err != nil {
		t.Fatal(err)
	}
	if db.query != `SELECT "id"::text FROM "orders" WHERE "id"::text = ANY($1)` || len(db.args) != 1 || strings.Contains(db.query, "DROP") {
		t.Fatalf("%s %v", db.query, db.args)
	}
}

type argsDB struct {
	query string
	args  []any
}

func (a *argsDB) QueryReadOnly(_ context.Context, sql string, args ...any) ([][]any, error) {
	a.query, a.args = sql, args
	return nil, nil
}

// RL-FR-21: across windows any FAIL fails; a window that could not be evaluated (not merely sparse)
// makes the run INCONCLUSIVE; sparse windows are tolerated only next to a PASS; no PASS at all is
// INCONCLUSIVE.
func TestAggregateWindows(t *testing.T) {
	sparse := Result{Status: Inconclusive, Sparse: true}
	hard := Result{Status: Inconclusive}
	pass, fail, na := Result{Status: Pass}, Result{Status: Fail}, Result{Status: NotApplicable}
	for _, tc := range []struct {
		rs   []Result
		want Status
	}{
		{nil, Inconclusive},
		{[]Result{na}, Inconclusive},
		{[]Result{sparse}, Inconclusive},
		{[]Result{pass, sparse, na}, Pass},
		{[]Result{pass, hard}, Inconclusive},
		{[]Result{pass, hard, fail}, Fail},
		{[]Result{sparse, fail}, Fail},
	} {
		if got := AggregateWindows(tc.rs); got != tc.want {
			t.Errorf("%+v -> %s, want %s", tc.rs, got, tc.want)
		}
	}
	if Aggregate([]Result{pass, fail}) != Fail || Aggregate([]Result{pass, na}) != Pass || Aggregate(nil) != Inconclusive {
		t.Error("checkpoint aggregate")
	}
}

// RL-FR-20, RL-FR-21: a precondition with only minActions applies in every phase and keeps a window
// with fewer actions INCONCLUSIVE.
func TestPreconditionMinActionsOnly(t *testing.T) {
	i := expectInv("errorRate", map[string]any{"max": 0.5})
	i.Precondition = &struct {
		Phases     []string `json:"phases,omitempty"`
		MinActions int      `json:"minActions,omitempty"`
	}{MinActions: 3}
	if r := Evaluate(context.Background(), i, Observations{Phase: "mixed", Outcomes: outs("ok", "ok")}); r.Status != Inconclusive || !r.Sparse {
		t.Fatalf("below minActions: %+v", r)
	}
	if r := Evaluate(context.Background(), i, Observations{Phase: "recovery", Outcomes: outs("ok", "ok", "ok")}); r.Status != Pass {
		t.Fatalf("enough actions: %+v", r)
	}
}
