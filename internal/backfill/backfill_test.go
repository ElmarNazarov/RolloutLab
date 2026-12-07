package backfill

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

func decl(fallback bool) releases.BackfillDecl {
	d := releases.BackfillDecl{Table: "orders_bf", Set: map[string]string{"shipping_status": "status"}, Key: "id", BatchSize: 7}
	if fallback {
		d.NullFallback = map[string]string{"shipping_status": "legacy-unknown"}
	}
	return d
}

func TestValidateRejectsExpressions(t *testing.T) {
	for _, d := range []releases.BackfillDecl{
		{Table: "orders; drop", Key: "id", Set: map[string]string{"a": "b"}},
		{Table: "orders", Key: "id", Set: map[string]string{"a": "now()"}},
		{Table: "orders", Key: "id"},
		{Table: "orders", Key: "id", Set: map[string]string{"a": "b"}, NullFallback: map[string]string{"c": "x"}},
	} {
		if Validate(d) == nil {
			t.Fatalf("accepted %+v", d)
		}
	}
	b, _ := Statements(decl(true), "bigint")
	if !strings.Contains(b, `COALESCE("status", 'legacy-unknown')`) {
		t.Fatal(b)
	}
}

// RL-FR-14, RL-FR-19, RL-T-13: interrupted backfill resumes from its checkpoint and converges.
func TestInterruptResume(t *testing.T) {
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
	setup := `DROP TABLE IF EXISTS orders_bf; DROP TABLE IF EXISTS _rolloutlab_backfill;
CREATE TABLE orders_bf (id bigserial PRIMARY KEY, status text, shipping_status text);
INSERT INTO orders_bf (status) SELECT CASE WHEN g % 10 = 0 THEN NULL ELSE 'new' END FROM generate_series(1, 100) g;`
	if err := db.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(ctx, db.Pool, decl(true), Options{RunID: "r1", FailAfterBatches: 3})
	if !errors.Is(err, ErrInjected) || rep.Batches != 3 || rep.Rows != 21 || rep.Remaining != 79 {
		t.Fatalf("interrupted: %+v %v", rep, err)
	}
	rep, err = Run(ctx, db.Pool, decl(true), Options{RunID: "r1"})
	if err != nil || !rep.Resumed || !rep.Done || rep.Remaining != 0 || rep.Rows != 100 {
		t.Fatalf("resume: %+v %v", rep, err)
	}
	// Rows written later by an old version are picked up by a re-run (idempotent).
	if err := db.Exec(ctx, "INSERT INTO orders_bf (status) VALUES ('new'), (NULL)"); err != nil {
		t.Fatal(err)
	}
	rep, err = Run(ctx, db.Pool, decl(true), Options{RunID: "r1"})
	if err != nil || rep.Remaining != 0 {
		t.Fatalf("rerun: %+v %v", rep, err)
	}
	// Without the null fallback the legacy edge class stays incomplete (negative scenario S1-neg).
	if err := db.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	rep, err = Run(ctx, db.Pool, decl(false), Options{RunID: "r2"})
	if err != nil || rep.Remaining != 10 {
		t.Fatalf("no fallback: %+v %v", rep, err)
	}
}

// RL-FR-14, RL-FR-19: a multi-column backfill only fills NULL targets; a value an acknowledged
// write already stored in one column is never overwritten because another column is still NULL.
func TestMultiColumnBackfillKeepsWrittenValues(t *testing.T) {
	d := releases.BackfillDecl{Table: "orders", Key: "id", Set: map[string]string{"a": "src_a", "b": "src_b"},
		NullFallback: map[string]string{"b": "x"}}
	b, _ := Statements(d, "bigint")
	for _, want := range []string{`"a" = COALESCE(t."a", "src_a")`, `"b" = COALESCE(t."b", COALESCE("src_b", 'x'))`} {
		if !strings.Contains(b, want) {
			t.Fatalf("missing %s in\n%s", want, b)
		}
	}
}
