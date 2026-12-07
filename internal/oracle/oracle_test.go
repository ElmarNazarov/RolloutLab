package oracle

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
	"github.com/rolloutlab/rolloutlab/schemas"
)

func inv(t *testing.T, name string) releases.Invariant {
	t.Helper()
	b, err := os.ReadFile("../../examples/warehouse/invariants/" + name + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	var i releases.Invariant
	if err := releases.Decode(b, schemas.Invariant, &i); err != nil {
		t.Fatal(err)
	}
	return i
}

type fakeDB struct {
	rows  [][]any
	err   error
	query string
}

func (f *fakeDB) QueryReadOnly(_ context.Context, sql string, _ ...any) ([][]any, error) {
	f.query = sql
	return f.rows, f.err
}

func outs(classes ...string) []workload.Outcome {
	var o []workload.Outcome
	for i, c := range classes {
		x := workload.Outcome{Class: c}
		x.Seq = i
		if c == workload.ServerError {
			x.Status = 500
		}
		o = append(o, x)
	}
	return o
}

// RL-FR-20, RL-FR-21: errors fail, too few actions are INCONCLUSIVE (never PASS).
func TestErrorRate(t *testing.T) {
	i := inv(t, "no-server-errors-v1")
	r := Evaluate(context.Background(), i, Observations{Phase: "mixed", Outcomes: outs("ok", "ok", "server-error", "ok")})
	if r.Status != Fail {
		t.Fatalf("%+v", r)
	}
	r = Evaluate(context.Background(), i, Observations{Phase: "mixed", Outcomes: outs("ok")})
	if r.Status != Inconclusive {
		t.Fatalf("%+v", r)
	}
	r = Evaluate(context.Background(), i, Observations{Phase: "mixed", Outcomes: outs("ok", "intentional-reject", "ok")})
	if r.Status != Pass {
		t.Fatalf("%+v", r)
	}
}

func TestPreconditionPhase(t *testing.T) {
	i := inv(t, "shipping-status-complete-v1")
	if r := Evaluate(context.Background(), i, Observations{Phase: "mixed", DB: &fakeDB{}}); r.Status != NotApplicable {
		t.Fatalf("%+v", r)
	}
	db := &fakeDB{rows: [][]any{{int64(6)}}}
	r := Evaluate(context.Background(), i, Observations{Phase: "final", DB: db})
	if r.Status != Fail || !strings.Contains(db.query, `"shipping_status" IS NULL`) {
		t.Fatalf("%+v %s", r, db.query)
	}
	if Aggregate([]Result{{Status: NotApplicable}}) != Inconclusive || Aggregate([]Result{{Status: Pass}, {Status: Inconclusive}}) != Inconclusive {
		t.Fatal("aggregate must never report pass without evidence")
	}
}

func TestAckLedger(t *testing.T) {
	i := inv(t, "acknowledged-writes-preserved-v1")
	acks := []workload.Ack{{ID: "1"}, {ID: "2"}, {ID: "3"}}
	r := Evaluate(context.Background(), i, Observations{Phase: "final", Ledger: acks, DB: &fakeDB{rows: [][]any{{"1"}, {"3"}}}})
	if r.Status != Fail || !strings.Contains(r.Evidence[0], "2") {
		t.Fatalf("%+v", r)
	}
	acks = []workload.Ack{{ID: "1", Seq: 0}, {ID: "2", Seq: 1}, {ID: "3", Seq: 2}}
	r = Evaluate(context.Background(), i, Observations{Phase: "final", Ledger: acks, DB: &fakeDB{rows: [][]any{{"1"}, {"3"}}}, ExcludedAcks: map[string]bool{acks[1].Ref(): true}})
	if r.Status != Pass {
		t.Fatalf("declared loss: %+v", r)
	}
	if r := Evaluate(context.Background(), i, Observations{Phase: "final", DB: &fakeDB{}}); r.Status != Inconclusive {
		t.Fatalf("%+v", r)
	}
}

// Read-only enforcement against a real PostgreSQL (ROLLOUTLAB_TEST_PG_DSN).
func TestReadOnlyEnforced(t *testing.T) {
	dsn := os.Getenv("ROLLOUTLAB_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("ROLLOUTLAB_TEST_PG_DSN not set")
	}
	ctx := context.Background()
	db, err := labdb.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Exec(ctx, "DROP TABLE IF EXISTS oracle_t; CREATE TABLE oracle_t (id int, v text); INSERT INTO oracle_t VALUES (1, NULL), (2, 'x');"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.QueryReadOnly(ctx, "WITH d AS (DELETE FROM oracle_t RETURNING 1) SELECT count(*) FROM d"); err == nil {
		t.Fatal("write succeeded in read-only oracle transaction")
	}
	var i releases.Invariant
	i.ID = "t"
	i.Expect = map[string]map[string]any{"notNull": {"table": "oracle_t", "column": "v"}}
	if r := Evaluate(ctx, i, Observations{Phase: "final", DB: db}); r.Status != Fail || r.Observed["count"] != int64(1) {
		t.Fatalf("%+v", r)
	}
	i.Expect = map[string]map[string]any{"notNull": {"table": "missing_table", "column": "v"}}
	if r := Evaluate(ctx, i, Observations{Phase: "final", DB: db}); r.Status != Inconclusive {
		t.Fatalf("%+v", r)
	}
}

// RL-FR-21, RL-FR-23: declared loss is keyed by ledger entry, not by database id, so a new
// acknowledged write that reuses a lost id (rewound sequence after a restore) is still checked.
func TestAckExclusionByLedgerEntry(t *testing.T) {
	i := inv(t, "acknowledged-writes-preserved-v1")
	lost := workload.Ack{ID: "7", Table: "orders", Step: 4, Seq: 1}
	reused := workload.Ack{ID: "7", Table: "orders", Step: 1005, Seq: 0}
	r := Evaluate(context.Background(), i, Observations{Phase: "recovery", Ledger: []workload.Ack{lost, reused},
		DB: &fakeDB{rows: nil}, ExcludedAcks: map[string]bool{lost.Ref(): true}})
	if r.Status != Fail {
		t.Fatalf("a new write reusing a declared-lost id was excluded: %+v", r)
	}
}

// RL-FR-21: ackedPresent only checks acks recorded for its own table.
func TestAckedPresentFiltersByTable(t *testing.T) {
	i := inv(t, "acknowledged-writes-preserved-v1")
	table := str(i.Expect["ackedPresent"], "table")
	acks := []workload.Ack{{ID: "1", Table: table, Seq: 0}, {ID: "900", Table: "payments", Seq: 1}, {ID: "2", Seq: 2}}
	db := &fakeDB{rows: [][]any{{"1"}, {"2"}}}
	r := Evaluate(context.Background(), i, Observations{Phase: "final", Ledger: acks, DB: db})
	if r.Status != Pass || r.Observed["acked"] != 2 {
		t.Fatalf("payments ack checked against %s: %+v", table, r)
	}
	only := []workload.Ack{{ID: "900", Table: "payments"}}
	if r := Evaluate(context.Background(), i, Observations{Phase: "final", Ledger: only, DB: db}); r.Status != Inconclusive {
		t.Fatalf("no acks for the table must be INCONCLUSIVE, got %+v", r)
	}
}
