package labdb

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func clientArgv(root bool, db string) []string {
	u := "app"
	if root {
		u = "root"
	}
	argv := []string{"mysql", "--protocol=TCP", "-h127.0.0.1", "-u" + u, "-psecret", "--batch", "--skip-column-names"}
	if db != "" {
		argv = append(argv, db)
	}
	return argv
}

type call struct {
	argv  []string
	stdin string
}

// RL-FR-20, RL-NFR-12: oracle predicates on MySQL run as a SELECT-only account inside a rolled
// back READ ONLY transaction; multi-statement text and positional arguments are refused.
func TestMySQLReadOnlyOracle(t *testing.T) {
	var calls []call
	run := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
		calls = append(calls, call{argv, string(stdin)})
		if strings.Contains(string(stdin), "boom") {
			return nil, []byte("mysql: [Warning] Using a password on the command line interface can be insecure.\nERROR 1146 (42S02): Table 'app.boom' doesn't exist\n"), 1, nil
		}
		return []byte("3\tNULL\ta\\tb\n"), nil, 0, nil
	}
	d, err := ConnectMySQL(context.Background(), run, clientArgv, "app", "secret")
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].stdin != "SELECT 1" || !slices.Contains(calls[1].argv, "-uroot") ||
		!strings.Contains(calls[1].stdin, "GRANT SELECT ON `app`.* TO 'rl_oracle'@'%'") || strings.Contains(calls[1].stdin, "ALL") {
		t.Fatalf("connect calls %+v", calls)
	}
	rows, err := d.QueryReadOnly(context.Background(), "SELECT count(*) FROM \"orders\";")
	if err != nil {
		t.Fatal(err)
	}
	last := calls[len(calls)-1]
	if !slices.Contains(last.argv, "-u"+OracleUser) || !strings.Contains(last.stdin, "START TRANSACTION READ ONLY;\nSELECT count(*) FROM \"orders\";\nROLLBACK;") ||
		!strings.Contains(last.stdin, "ANSI_QUOTES") || !strings.Contains(last.stdin, "max_execution_time") {
		t.Fatalf("oracle call %+v", last)
	}
	if len(rows) != 1 || rows[0][0] != "3" || rows[0][1] != nil || rows[0][2] != "a\tb" {
		t.Fatalf("rows %#v", rows)
	}
	n := len(calls)
	for _, q := range []string{"SELECT 1; DELETE FROM orders", "SELECT 1 /* unterminated", "SELECT 'x", "SELECT 1\\G", ""} {
		if _, err := d.QueryReadOnly(context.Background(), q); err == nil {
			t.Fatalf("%q accepted", q)
		}
	}
	if _, err := d.QueryReadOnly(context.Background(), "SELECT 1", 1); err == nil {
		t.Fatal("positional args accepted")
	}
	if len(calls) != n {
		t.Fatal("refused query reached the database")
	}
	err = d.Exec(context.Background(), "SELECT * FROM boom")
	if err == nil || strings.Contains(err.Error(), "password") || !strings.Contains(err.Error(), "1146") {
		t.Fatalf("exec error %v", err)
	}
	if err := SetFlag(context.Background(), d, "new'checkout", true); err != nil {
		t.Fatal(err)
	}
	if s := calls[len(calls)-1].stdin; strings.Contains(s, "new'checkout") || !strings.Contains(s, HexLiteral("new'checkout")) {
		t.Fatalf("flag name not hex-encoded: %s", s)
	}
}

// RL-FR-20: statement separators inside quotes and comments do not count; outside they do.
func TestSingleStatement(t *testing.T) {
	for _, ok := range []string{"SELECT ';'", "SELECT \"a;b\"", "SELECT 1 -- ;\n", "SELECT 1 # ;", "SELECT /* ; */ 1", "SELECT 'it''s'", "SELECT 'a\\';b'", "SELECT `a;b`"} {
		if !SingleStatement(ok) {
			t.Fatalf("%q refused", ok)
		}
	}
	for _, bad := range []string{"SELECT 1; SELECT 2", "SELECT 1 /* x", "SELECT 'x", "SELECT 1 \\g"} {
		if SingleStatement(bad) {
			t.Fatalf("%q accepted", bad)
		}
	}
}

// RL-FR-13, RL-FR-23: snapshots use mysqldump with fixed options; restores stage the dump in a
// scratch database.
func TestMySQLSnapshotArgv(t *testing.T) {
	d := DumpArgv(clientArgv(true, "app"))
	if d[0] != "mysqldump" || d[len(d)-1] != "app" || !slices.Contains(d, "--single-transaction") || slices.Contains(d, "--batch") || !slices.Contains(d, "-uroot") {
		t.Fatalf("dump argv %v", d)
	}
	s := string(StageScript(RestoreScratch, []byte("CREATE TABLE t (id int);")))
	if !strings.HasPrefix(s, "DROP DATABASE IF EXISTS `rl_restore`;\nCREATE DATABASE `rl_restore`;\nUSE `rl_restore`;\n") || !strings.HasSuffix(s, "CREATE TABLE t (id int);") {
		t.Fatalf("stage script %q", s)
	}
	if HexLiteral("") != "''" || HexLiteral("1'") != "X'3127'" {
		t.Fatal("hex literal")
	}
}
