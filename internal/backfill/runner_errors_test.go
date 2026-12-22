package backfill

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// scriptedMySQL answers each runner script by the first matching rule; a rule may fail the script.
type scriptedMySQL struct {
	rules   []mysqlRule
	scripts []string
}

type mysqlRule struct {
	match string
	rows  [][]any
	err   error
	hook  func()
}

func (s *scriptedMySQL) Script(_ context.Context, sql string) ([][]any, error) {
	s.scripts = append(s.scripts, sql)
	for i, r := range s.rules {
		if strings.Contains(sql, r.match) {
			if r.hook != nil {
				r.hook()
			}
			// Batch rules are consumed in order so a run can see several batches.
			if r.match == "START TRANSACTION" {
				s.rules = append(s.rules[:i:i], s.rules[i+1:]...)
			}
			return r.rows, r.err
		}
	}
	return nil, nil
}

var errScript = errors.New("mysql client failed")

func okKey() mysqlRule {
	return mysqlRule{match: "information_schema.columns", rows: [][]any{{"bigint", "bigint", nil, nil}}}
}

// RL-FR-13, RL-FR-14: every failure of the MySQL runner surfaces as an error with the right code
// and never reports the backfill as done; a corrupt checkpoint or batch answer is INTERNAL, a
// rejected batch is INVALID_INPUT, an unknown or unsupported key stops before any write.
func TestRunMySQLFailures(t *testing.T) {
	d := releases.BackfillDecl{Table: "orders", Key: "id", BatchSize: 2, Set: map[string]string{"a": "b"}}
	empty := mysqlRule{match: "SELECT last_key IS NULL"}
	for _, tc := range []struct {
		name  string
		rules []mysqlRule
		code  domain.Code
		plain bool // the scripter's own error is returned unwrapped
	}{
		{"checkpoint table", []mysqlRule{{match: "CREATE TABLE IF NOT EXISTS", err: errScript}}, "", true},
		{"key lookup", []mysqlRule{{match: "information_schema.columns", err: errScript}}, "", true},
		{"key missing", []mysqlRule{{match: "information_schema.columns"}}, domain.CodeInvalidInput, false},
		{"key unsupported", []mysqlRule{{match: "information_schema.columns", rows: [][]any{{"double", "double", nil, nil}}}}, domain.CodeUnsupported, false},
		{"checkpoint read", []mysqlRule{okKey(), {match: "SELECT last_key IS NULL", err: errScript}}, "", true},
		{"checkpoint insert", []mysqlRule{okKey(), empty, {match: "INSERT INTO", err: errScript}}, "", true},
		{"corrupt batches", []mysqlRule{okKey(), {match: "SELECT last_key IS NULL", rows: [][]any{{"0", "31", "x", "1", "0"}}}}, domain.CodeInternal, false},
		{"corrupt rows", []mysqlRule{okKey(), {match: "SELECT last_key IS NULL", rows: [][]any{{"0", "31", "1", "x", "0"}}}}, domain.CodeInternal, false},
		{"corrupt key", []mysqlRule{okKey(), {match: "SELECT last_key IS NULL", rows: [][]any{{"0", "zz", "1", "1", "0"}}}}, domain.CodeInternal, false},
		{"batch rejected", []mysqlRule{okKey(), empty, {match: "START TRANSACTION", err: errScript}}, domain.CodeInvalidInput, false},
		{"batch count", []mysqlRule{okKey(), empty, {match: "START TRANSACTION", rows: [][]any{{"many", ""}}}}, domain.CodeInternal, false},
		{"batch key", []mysqlRule{okKey(), empty, {match: "START TRANSACTION", rows: [][]any{{"1", "zz"}}}}, domain.CodeInternal, false},
		{"remaining query", []mysqlRule{okKey(), empty, {match: "START TRANSACTION", rows: [][]any{{"0", ""}}}, {match: "SELECT COUNT(*) FROM", err: errScript}}, "", true},
		{"remaining value", []mysqlRule{okKey(), empty, {match: "START TRANSACTION", rows: [][]any{{"0", ""}}}, {match: "SELECT COUNT(*) FROM", rows: [][]any{{"?"}}}}, domain.CodeInternal, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &scriptedMySQL{rules: tc.rules}
			rep, err := RunMySQL(context.Background(), f, d, Options{RunID: "r"})
			if err == nil {
				t.Fatalf("no error, report %+v", rep)
			}
			if rep != nil && rep.Done && tc.name != "remaining query" && tc.name != "remaining value" {
				t.Fatalf("failed run reported done: %+v", rep)
			}
			if tc.plain {
				if !errors.Is(err, errScript) {
					t.Fatalf("want the scripter error, got %v", err)
				}
				return
			}
			if got := domain.CodeOf(err); got != tc.code {
				t.Fatalf("code %s, want %s (%v)", got, tc.code, err)
			}
		})
	}
}

// RL-FR-14: an invalid recipe is rejected before any script reaches the database.
func TestRunMySQLValidatesFirst(t *testing.T) {
	f := &scriptedMySQL{}
	_, err := RunMySQL(context.Background(), f, releases.BackfillDecl{Table: "orders", Key: "id", Set: map[string]string{"a": "now()"}}, Options{})
	if domain.CodeOf(err) != domain.CodeInvalidInput || len(f.scripts) != 0 {
		t.Fatalf("err %v, scripts %d", err, len(f.scripts))
	}
}

// RL-FR-14: without a run id or batch size the run is keyed by table and batches 1000 keys.
func TestRunMySQLDefaults(t *testing.T) {
	f := &scriptedMySQL{rules: []mysqlRule{okKey(), {match: "SELECT last_key IS NULL"}, {match: "START TRANSACTION", rows: [][]any{{"0", ""}}}, {match: "SELECT COUNT(*) FROM", rows: [][]any{{"0"}}}}}
	rep, err := RunMySQL(context.Background(), f, releases.BackfillDecl{Table: "orders", Key: "id", Set: map[string]string{"a": "b"}}, Options{})
	if err != nil || rep.RunID != "backfill:orders" || !rep.Done || rep.LastKey != "" {
		t.Fatalf("%+v %v", rep, err)
	}
	all := strings.Join(f.scripts, "\n")
	if !strings.Contains(all, "LIMIT 1000") || !strings.Contains(all, labdb.HexLiteral("backfill:orders")) {
		t.Fatalf("defaults not applied:\n%s", all)
	}
}

// RL-FR-14: a cancelled run stops after the committed batch and reports its progress, not done.
func TestRunMySQLStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &scriptedMySQL{rules: []mysqlRule{okKey(), {match: "SELECT last_key IS NULL"},
		{match: "START TRANSACTION", rows: [][]any{{"2", "32"}}, hook: cancel},
		{match: "START TRANSACTION", rows: [][]any{{"2", "34"}}}}}
	d := releases.BackfillDecl{Table: "orders", Key: "id", BatchSize: 2, Set: map[string]string{"a": "b"}}
	rep, err := RunMySQL(ctx, f, d, Options{RunID: "r"})
	if !errors.Is(err, context.Canceled) || rep.Batches != 1 || rep.Rows != 2 || rep.Done || rep.Interrupted {
		t.Fatalf("%+v %v", rep, err)
	}
}

// RL-FR-14: the PostgreSQL runner rejects an invalid recipe and an unknown key column before it
// writes, keys a run by table by default, and a batch PostgreSQL rejects (a type mismatch) is an
// INVALID_INPUT error that leaves the checkpoint at its last committed batch.
func TestRunPostgresErrorsAndDefaults(t *testing.T) {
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
	if _, err := Run(ctx, db.Pool, releases.BackfillDecl{Table: "x;y", Key: "id", Set: map[string]string{"a": "b"}}, Options{}); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("invalid recipe: %v", err)
	}
	if err := db.Exec(ctx, `DROP TABLE IF EXISTS bf_err; DROP TABLE IF EXISTS _rolloutlab_backfill;
CREATE TABLE bf_err (id int PRIMARY KEY, src text, dst int);
INSERT INTO bf_err (id, src) SELECT g, 'v' || g FROM generate_series(1, 5) g;`); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, db.Pool, releases.BackfillDecl{Table: "bf_err", Key: "nope", Set: map[string]string{"dst": "src"}}, Options{}); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("unknown key column: %v", err)
	}
	// dst is an integer, src text: PostgreSQL refuses the batch.
	rep, err := Run(ctx, db.Pool, releases.BackfillDecl{Table: "bf_err", Key: "id", Set: map[string]string{"dst": "src"}}, Options{})
	if domain.CodeOf(err) != domain.CodeInvalidInput || rep == nil || rep.Done || rep.Batches != 0 || rep.RunID != "backfill:bf_err" {
		t.Fatalf("rejected batch: %+v %v", rep, err)
	}
	rows, err := db.QueryReadOnly(ctx, "SELECT batches, done::text FROM _rolloutlab_backfill WHERE run_id = 'backfill:bf_err'")
	if err != nil || len(rows) != 1 || toText(rows[0][0]) != "0" || toText(rows[0][1]) != "false" {
		t.Fatalf("checkpoint after rejected batch: %v %v", rows, err)
	}
	// Default batch size (1000) converts every row in one batch.
	if err := db.Exec(ctx, "ALTER TABLE bf_err ALTER COLUMN dst TYPE text"); err != nil {
		t.Fatal(err)
	}
	rep, err = Run(ctx, db.Pool, releases.BackfillDecl{Table: "bf_err", Key: "id", Set: map[string]string{"dst": "src"}}, Options{})
	if err != nil || !rep.Resumed || !rep.Done || rep.Batches != 1 || rep.Rows != 5 || rep.LastKey != "5" || rep.Remaining != 0 {
		t.Fatalf("default batch size: %+v %v", rep, err)
	}
}

func toText(v any) string { return fmt.Sprint(v) }
