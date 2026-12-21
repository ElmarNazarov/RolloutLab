package backfill

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-13, RL-FR-14: the checkpoint key travels as text; each MySQL key type converts back
// exactly (integers, decimals, dates, character keys in their own collation, binary keys as hex);
// other key types are UNSUPPORTED, never compared approximately.
func TestMySQLKeyCodec(t *testing.T) {
	for _, tc := range []struct {
		dataType, columnType, charset, collation string
		toText, fromText                         string
	}{
		{"bigint", "bigint", "", "", "CAST(x AS CHAR)", "CAST(@v AS SIGNED)"},
		{"int", "int unsigned", "", "", "CAST(x AS CHAR)", "CAST(@v AS UNSIGNED)"},
		{"decimal", "decimal(12,2)", "", "", "CAST(x AS CHAR)", "CAST(@v AS DECIMAL(65,30))"},
		{"varchar", "varchar(40)", "utf8mb4", "utf8mb4_0900_ai_ci", "x", "(CONVERT(@v USING utf8mb4) COLLATE utf8mb4_0900_ai_ci)"},
		{"binary", "binary(16)", "", "", "HEX(x)", "UNHEX(@v)"},
		{"datetime", "datetime(3)", "", "", "CAST(x AS CHAR)", "CAST(@v AS DATETIME(6))"},
		{"date", "date", "", "", "CAST(x AS CHAR)", "CAST(@v AS DATE)"},
	} {
		c, err := mysqlKeyCodec(tc.dataType, tc.columnType, tc.charset, tc.collation)
		if err != nil || c.toText("x") != tc.toText || c.fromText("@v") != tc.fromText {
			t.Errorf("%s: %v %q %q", tc.columnType, err, c.toText("x"), c.fromText("@v"))
		}
	}
	for _, typ := range []string{"double", "json", "blob", "enum"} {
		if _, err := mysqlKeyCodec(typ, typ, "", ""); domain.CodeOf(err) != domain.CodeUnsupported {
			t.Errorf("%s key: %v", typ, err)
		}
	}
	if _, err := mysqlKeyCodec("varchar", "varchar(4)", "utf8mb4", "x) OR (1"); err == nil {
		t.Error("malformed collation accepted")
	}
}

// RL-FR-13, RL-FR-14: the MySQL batch selects the next keys in key order under lock, fills only
// NULL targets from the row's old values (a derived table, so one assignment never sees another's
// result), and checkpoints the largest key in the same transaction; fallbacks travel as hex.
func TestMySQLStatements(t *testing.T) {
	d := releases.BackfillDecl{Table: "orders", Key: "id", BatchSize: 50, Set: map[string]string{"a": "src_a", "b": "a"},
		NullFallback: map[string]string{"b": "it's"}}
	c, _ := mysqlKeyCodec("bigint", "bigint", "", "")
	batch, needed := MySQLStatements(d, c, "run-1")
	for _, want := range []string{
		"START TRANSACTION;",
		`FROM "orders" s WHERE (@rl_last IS NULL OR s."id" > CAST(@rl_last AS SIGNED)) AND (s."a" IS NULL OR s."b" IS NULL) ORDER BY s."id" LIMIT 50 FOR UPDATE`,
		`UPDATE "orders" t JOIN (SELECT s."id" AS rl_k, s."src_a" AS rl_s0, s."a" AS rl_s1 FROM "orders" s`,
		`SET t."a" = COALESCE(t."a", b.rl_s0), t."b" = COALESCE(t."b", COALESCE(b.rl_s1, CONVERT(` + labdb.HexLiteral("it's") + ` USING utf8mb4)))`,
		`UPDATE "_rolloutlab_backfill" SET last_key = IF(@rl_n > 0, CAST(@rl_max AS CHAR), last_key)`,
		"WHERE run_id = CONVERT(" + labdb.HexLiteral("run-1") + " USING utf8mb4)",
		"COMMIT;",
	} {
		if !strings.Contains(batch, want) {
			t.Fatalf("batch lacks %s:\n%s", want, batch)
		}
	}
	if strings.Contains(batch, "it's") || needed != `SELECT COUNT(*) FROM "orders" t WHERE (t."a" IS NULL OR t."b" IS NULL)` {
		t.Fatalf("needed %q / batch %s", needed, batch)
	}
}

// fakeMySQL answers the runner's scripts from a scripted checkpoint and batch results.
type fakeMySQL struct {
	scripts    []string
	checkpoint [][]any
	batches    [][]any // one row per batch: n, hex(last key)
	remaining  string
}

func (f *fakeMySQL) Script(_ context.Context, sql string) ([][]any, error) {
	f.scripts = append(f.scripts, sql)
	switch {
	case strings.Contains(sql, "information_schema.columns"):
		return [][]any{{"bigint", "bigint", nil, nil}}, nil
	case strings.Contains(sql, "START TRANSACTION"):
		if len(f.batches) == 0 {
			return [][]any{{"0", ""}}, nil
		}
		b := f.batches[0]
		f.batches = f.batches[1:]
		return [][]any{b}, nil
	case strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(sql, mysqlANSI)), "SELECT last_key IS NULL"):
		return f.checkpoint, nil
	case strings.Contains(sql, "SELECT COUNT(*)"):
		return [][]any{{f.remaining}}, nil
	}
	return nil, nil
}

// RL-FR-13, RL-FR-14, RL-FR-19: an interrupted MySQL backfill reports the fault and resumes from
// the checkpoint key; a completed run starts over (idempotent re-run).
func TestRunMySQLFlow(t *testing.T) {
	d := releases.BackfillDecl{Table: "orders", Key: "id", BatchSize: 2, Set: map[string]string{"a": "b"}}
	f := &fakeMySQL{batches: [][]any{{"2", "32"}, {"2", "34"}, {"1", "35"}}, remaining: "1"}
	rep, err := RunMySQL(context.Background(), f, d, Options{RunID: "r", FailAfterBatches: 2})
	if !errors.Is(err, ErrInjected) || rep.Batches != 2 || rep.Rows != 4 || rep.LastKey != "4" || rep.Remaining != 1 || rep.Resumed {
		t.Fatalf("interrupted: %+v %v", rep, err)
	}
	if !strings.Contains(strings.Join(f.scripts, "\n"), "INSERT INTO \"_rolloutlab_backfill\"") {
		t.Fatal("checkpoint row not created")
	}
	f = &fakeMySQL{checkpoint: [][]any{{"0", "34", "2", "4", "0"}}, batches: [][]any{{"1", "35"}}, remaining: "0"}
	rep, err = RunMySQL(context.Background(), f, d, Options{RunID: "r"})
	if err != nil || !rep.Resumed || !rep.Done || rep.Rows != 5 || rep.Batches != 3 || rep.LastKey != "5" {
		t.Fatalf("resume: %+v %v", rep, err)
	}
	if !strings.Contains(f.scripts[3], "SET @rl_last = CONVERT("+labdb.HexLiteral("4")+" USING utf8mb4);") {
		t.Fatalf("resume does not start after the checkpoint key: %s", f.scripts[3])
	}
	f = &fakeMySQL{checkpoint: [][]any{{"0", "35", "3", "5", "1"}}, remaining: "0"}
	if rep, err = RunMySQL(context.Background(), f, d, Options{RunID: "r"}); err != nil || !rep.Done {
		t.Fatalf("rerun: %+v %v", rep, err)
	}
	if !strings.Contains(f.scripts[3], "SET @rl_last = NULL;") {
		t.Fatalf("re-run after completion must start over: %s", f.scripts[3])
	}
}

// clientScripter runs scripts through a mysql client on PATH that reaches a MySQL server with the
// lab identity (lab.MySQLClientArgv), e.g. this test binary inside a mysql:8 container.
type clientScripter struct{ db *labdb.MySQLDB }

func (c clientScripter) Script(ctx context.Context, sql string) ([][]any, error) {
	return c.db.Script(ctx, sql)
}

// RL-FR-13, RL-FR-14, RL-FR-19, RL-T-13: on a real MySQL server an interrupted backfill resumes
// from its checkpoint and converges; rows written later are picked up by a re-run; without the
// null fallback the legacy class stays incomplete (same scenario as TestInterruptResume).
func TestInterruptResumeMySQL(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_MYSQL_CLIENT") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_MYSQL_CLIENT=1 where the mysql client reaches a MySQL lab server")
	}
	ctx := context.Background()
	run := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Stdin = strings.NewReader(string(stdin))
		var out, errb strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return []byte(out.String()), []byte(errb.String()), ee.ExitCode(), nil
		}
		return []byte(out.String()), []byte(errb.String()), 0, err
	}
	db, err := labdb.ConnectMySQL(ctx, run, lab.MySQLClientArgv, lab.DBName, lab.LabSecretValue)
	if err != nil {
		t.Fatal(err)
	}
	setup := `DROP TABLE IF EXISTS orders_bf; DROP TABLE IF EXISTS _rolloutlab_backfill;
CREATE TABLE orders_bf (id bigint AUTO_INCREMENT PRIMARY KEY, status varchar(20), shipping_status varchar(20));
INSERT INTO orders_bf (status) WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 100)
  SELECT CASE WHEN n % 10 = 0 THEN NULL ELSE 'new' END FROM g;`
	if err := db.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	sc := clientScripter{db}
	rep, err := RunMySQL(ctx, sc, decl(true), Options{RunID: "r1", FailAfterBatches: 3})
	if !errors.Is(err, ErrInjected) || rep.Batches != 3 || rep.Rows != 21 || rep.Remaining != 79 || rep.LastKey != "21" {
		t.Fatalf("interrupted: %+v %v", rep, err)
	}
	rep, err = RunMySQL(ctx, sc, decl(true), Options{RunID: "r1"})
	if err != nil || !rep.Resumed || !rep.Done || rep.Remaining != 0 || rep.Rows != 100 {
		t.Fatalf("resume: %+v %v", rep, err)
	}
	rows, err := db.QueryReadOnly(ctx, "SELECT COUNT(*) FROM orders_bf WHERE shipping_status = 'legacy-unknown'")
	if err != nil || rows[0][0] != "10" {
		t.Fatalf("fallback rows: %v %v", rows, err)
	}
	if err := db.Exec(ctx, "INSERT INTO orders_bf (status) VALUES ('new'), (NULL)"); err != nil {
		t.Fatal(err)
	}
	if rep, err = RunMySQL(ctx, sc, decl(true), Options{RunID: "r1"}); err != nil || rep.Remaining != 0 {
		t.Fatalf("rerun: %+v %v", rep, err)
	}
	if err := db.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	if rep, err = RunMySQL(ctx, sc, decl(false), Options{RunID: "r2"}); err != nil || rep.Remaining != 10 {
		t.Fatalf("no fallback: %+v %v", rep, err)
	}
	// Character keys resume in the column's collation; binary keys travel as hex.
	for _, ddl := range []string{
		"CREATE TABLE k_bf (id varchar(10) COLLATE utf8mb4_bin PRIMARY KEY, status varchar(20), shipping_status varchar(20))",
		"CREATE TABLE k_bf (id varbinary(10) PRIMARY KEY, status varchar(20), shipping_status varchar(20))",
	} {
		if err := db.Exec(ctx, "DROP TABLE IF EXISTS k_bf; DROP TABLE IF EXISTS _rolloutlab_backfill; "+ddl+
			"; INSERT INTO k_bf (id, status) VALUES ('A', 'x'), ('B', 'x'), ('a', 'x'), ('b', NULL), ('c', 'x');"); err != nil {
			t.Fatal(err)
		}
		d := releases.BackfillDecl{Table: "k_bf", Key: "id", BatchSize: 2, Set: map[string]string{"shipping_status": "status"}}
		if rep, err = RunMySQL(ctx, sc, d, Options{RunID: "k", FailAfterBatches: 1}); !errors.Is(err, ErrInjected) || rep.LastKey == "" {
			t.Fatalf("%s interrupted: %+v %v", ddl, rep, err)
		}
		if rep, err = RunMySQL(ctx, sc, d, Options{RunID: "k"}); err != nil || rep.Rows != 5 || rep.Remaining != 1 {
			t.Fatalf("%s resume: %+v %v", ddl, rep, err)
		}
	}
}
