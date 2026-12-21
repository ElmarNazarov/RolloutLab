package labdb

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// restoreFake answers the restore procedure's scripts: inventories and checksums per database.
type restoreFake struct {
	scripts   []string
	stageFail bool
	tables    map[string][]string // database -> "name\tTYPE" rows
	checksums map[string]string   // "db.table" -> checksum
	procs     string
}

func (f *restoreFake) run(_ context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
	sql := string(stdin)
	f.scripts = append(f.scripts, sql)
	switch {
	case strings.Contains(sql, "CREATE DATABASE") && strings.Contains(sql, "USE "):
		if f.stageFail {
			return nil, []byte("ERROR 1064 (42000) at line 9: syntax error"), 1, nil
		}
	case strings.HasPrefix(sql, "SELECT table_name, table_type"):
		for db, rows := range f.tables {
			if strings.Contains(sql, "table_schema = '"+db+"'") {
				return []byte(strings.Join(rows, "\n") + "\n"), nil, 0, nil
			}
		}
		return nil, nil, 0, nil
	case strings.HasPrefix(sql, "CHECKSUM TABLE"):
		var out []string
		for _, part := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(sql), "CHECKSUM TABLE "), ";"), ", ") {
			name := strings.ReplaceAll(part, "`", "")
			v, ok := f.checksums[name]
			if !ok {
				v = "NULL"
			}
			out = append(out, name+"\t"+v)
		}
		return []byte(strings.Join(out, "\n") + "\n"), nil, 0, nil
	case strings.HasPrefix(sql, "SELECT id FROM information_schema.processlist"):
		return []byte(f.procs), nil, 0, nil
	}
	return nil, nil, 0, nil
}

func rootArgv(root bool, database string) []string {
	return []string{"mysql", "-uroot", "-px", "--batch", "--skip-column-names"}
}

func goodRestoreFake() *restoreFake {
	return &restoreFake{
		tables: map[string][]string{
			RestoreScratch: {"orders\tBASE TABLE", "items\tBASE TABLE"},
			"app":          {"orders\tBASE TABLE", "after_snapshot\tBASE TABLE"},
		},
		checksums: map[string]string{RestoreScratch + ".orders": "11", RestoreScratch + ".items": "22"},
		procs:     "17\n23\n",
	}
}

var manifest = MySQLManifest{Tables: map[string]string{"orders": "11", "items": "22"}}

// RL-FR-13, RL-FR-20: a MySQL restore loads the snapshot into a scratch database, verifies its
// tables and checksums against the snapshot manifest, closes the lab user's sessions and swaps
// every table in one RENAME TABLE statement (atomic), then drops the old tables.
func TestRestoreMySQLSequence(t *testing.T) {
	f := goodRestoreFake()
	if err := RestoreMySQL(context.Background(), f.run, rootArgv, "app", []byte("CREATE TABLE orders (id int);\n"), manifest); err != nil {
		t.Fatal(err)
	}
	stage := f.scripts[0]
	if !strings.HasPrefix(stage, "DROP DATABASE IF EXISTS `"+RestoreScratch+"`;\nCREATE DATABASE `"+RestoreScratch+"`;\nUSE `"+RestoreScratch+"`;\n") ||
		!strings.HasSuffix(stage, "CREATE TABLE orders (id int);\n") {
		t.Fatalf("stage script %q", stage)
	}
	all := strings.Join(f.scripts, "\n----\n")
	var swap string
	for _, s := range f.scripts {
		if strings.Contains(s, "RENAME TABLE") {
			swap = s
		}
	}
	for _, want := range []string{"KILL CONNECTION 17;", "KILL CONNECTION 23;"} {
		if !strings.Contains(all, want) {
			t.Fatalf("missing %s in\n%s", want, all)
		}
	}
	renames := "RENAME TABLE `app`.`after_snapshot` TO `" + RestoreOld + "`.`after_snapshot`, `app`.`orders` TO `" + RestoreOld + "`.`orders`, " +
		"`" + RestoreScratch + "`.`items` TO `app`.`items`, `" + RestoreScratch + "`.`orders` TO `app`.`orders`;"
	if strings.Count(swap, "RENAME TABLE") != 1 || !strings.Contains(swap, renames) || !strings.Contains(swap, "SET SESSION lock_wait_timeout") ||
		strings.Index(swap, "CREATE DATABASE `"+RestoreOld+"`") > strings.Index(swap, "RENAME") || strings.Index(swap, "DROP DATABASE `"+RestoreOld+"`;") < strings.Index(swap, "RENAME") {
		t.Fatalf("swap script %q", swap)
	}
	if strings.Index(all, "KILL CONNECTION") > strings.Index(all, "RENAME TABLE") {
		t.Fatal("sessions closed after the swap")
	}
}

// RL-FR-13: any failure before the swap leaves the lab database untouched (no RENAME, no DROP of
// it) and is an infrastructure error; shapes the swap cannot move are UNSUPPORTED.
func TestRestoreMySQLFailuresLeaveOriginal(t *testing.T) {
	cases := map[string]struct {
		mut  func(f *restoreFake, m *MySQLManifest)
		code domain.Code
	}{
		"load fails midway": {func(f *restoreFake, m *MySQLManifest) { f.stageFail = true }, domain.CodeInternal},
		"checksum differs":  {func(f *restoreFake, m *MySQLManifest) { f.checksums[RestoreScratch+".items"] = "99" }, domain.CodeInternal},
		"table missing":     {func(f *restoreFake, m *MySQLManifest) { f.tables[RestoreScratch] = []string{"orders\tBASE TABLE"} }, domain.CodeInternal},
		"extra table":       {func(f *restoreFake, m *MySQLManifest) { delete(m.Tables, "items") }, domain.CodeInternal},
		"view in snapshot": {func(f *restoreFake, m *MySQLManifest) {
			f.tables[RestoreScratch] = append(f.tables[RestoreScratch], "orders_v\tVIEW")
		}, domain.CodeUnsupported},
		"trigger in lab": {func(f *restoreFake, m *MySQLManifest) { f.tables["app"] = append(f.tables["app"], "trg\tTRIGGER") }, domain.CodeUnsupported},
	}
	for name, tc := range cases {
		f := goodRestoreFake()
		m := MySQLManifest{Tables: map[string]string{"orders": "11", "items": "22"}}
		tc.mut(f, &m)
		err := RestoreMySQL(context.Background(), f.run, rootArgv, "app", []byte("x"), m)
		if domain.CodeOf(err) != tc.code {
			t.Errorf("%s: want %s, got %v", name, tc.code, err)
		}
		for _, s := range f.scripts {
			if strings.Contains(s, "RENAME TABLE") || strings.Contains(s, "DROP DATABASE IF EXISTS `app`") || strings.Contains(s, "KILL CONNECTION") {
				t.Errorf("%s: touched the lab database: %q", name, s)
			}
		}
		if last := f.scripts[len(f.scripts)-1]; !strings.Contains(last, "DROP DATABASE IF EXISTS `"+RestoreScratch+"`") {
			t.Errorf("%s: scratch database not dropped: %q", name, last)
		}
	}
	if err := RestoreMySQL(context.Background(), goodRestoreFake().run, rootArgv, "app", []byte("x"), MySQLManifest{}); err == nil {
		t.Error("restore without a snapshot manifest accepted")
	}
}

// RL-FR-13: the snapshot manifest comes from loading the dump into a verification scratch
// database (consistent with the dump by construction); a dump that does not load is refused.
func TestMySQLManifestOf(t *testing.T) {
	f := goodRestoreFake()
	f.tables[RestoreVerify] = []string{"orders\tBASE TABLE"}
	f.checksums[RestoreVerify+".orders"] = "11"
	m, err := MySQLManifestOf(context.Background(), f.run, rootArgv, []byte("dump"))
	if err != nil || len(m.Tables) != 1 || m.Tables["orders"] != "11" {
		t.Fatalf("manifest %+v %v", m, err)
	}
	if !strings.HasPrefix(f.scripts[0], "DROP DATABASE IF EXISTS `"+RestoreVerify+"`;") || !strings.Contains(f.scripts[len(f.scripts)-1], "DROP DATABASE IF EXISTS `"+RestoreVerify+"`") {
		t.Fatalf("verification scratch not staged and dropped: %v", f.scripts)
	}
	f = goodRestoreFake()
	f.stageFail = true
	if _, err := MySQLManifestOf(context.Background(), f.run, rootArgv, []byte("dump")); err == nil || !errors.Is(err, err) {
		t.Fatal("unloadable dump accepted")
	}
}

// clientRun runs argv on this host (the mysql client of a MySQL server container).
func clientRun(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.Bytes(), errb.Bytes(), ee.ExitCode(), nil
	}
	return out.Bytes(), errb.Bytes(), 0, err
}

// RL-FR-13: against a real MySQL server (this test binary inside a server container with the lab
// identity, ROLLOUTLAB_TEST_MYSQL_CLIENT=1): failed restores leave the database as it was, a good
// one swaps every table atomically.
func TestRestoreMySQLLocalServer(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_MYSQL_CLIENT") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_MYSQL_CLIENT=1 where the mysql client reaches a MySQL lab server")
	}
	ctx := context.Background()
	argv := func(root bool, db string) []string {
		a := []string{"mysql", "--protocol=TCP", "-h127.0.0.1", "-uroot", "-prolloutlab-ephemeral", "--batch", "--skip-column-names", "--default-character-set=utf8mb4"}
		if db != "" {
			a = append(a, db)
		}
		return a
	}
	q := func(sql string) string {
		out, errb, code, err := clientRun(ctx, argv(true, "app"), []byte(sql))
		if err != nil || code != 0 {
			t.Fatalf("%s: %v %s", sql, err, errb)
		}
		return strings.TrimSpace(string(out))
	}
	q("DROP TABLE IF EXISTS items, orders, after_snapshot; CREATE TABLE orders (id bigint PRIMARY KEY, s varchar(10)); CREATE TABLE items (id int PRIMARY KEY, order_id bigint, FOREIGN KEY (order_id) REFERENCES orders(id)); INSERT INTO orders VALUES (1,'a'),(2,NULL),(3,'c'); INSERT INTO items VALUES (1,1),(2,3);")
	dumpArgv := DumpArgv(argv(true, "app"))
	dump, errb, code, err := clientRun(ctx, dumpArgv, nil)
	if err != nil || code != 0 {
		t.Fatalf("dump: %v %s", err, errb)
	}
	m, err := MySQLManifestOf(ctx, clientRun, argv, dump)
	if err != nil || len(m.Tables) != 2 {
		t.Fatalf("manifest %+v %v", m, err)
	}
	q("CREATE TABLE after_snapshot (id int); DELETE FROM items WHERE id = 2; DELETE FROM orders WHERE id = 3;")
	state := func() string {
		return q("SELECT CONCAT((SELECT COUNT(*) FROM orders), '/', (SELECT COUNT(*) FROM items), '/', (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'app' AND table_name = 'after_snapshot'))")
	}
	wrong := MySQLManifest{Tables: map[string]string{}}
	for k, v := range m.Tables {
		wrong.Tables[k] = v + "0"
	}
	for name, tc := range map[string]struct {
		dump []byte
		m    MySQLManifest
	}{"truncated": {dump[:len(dump)/2], m}, "failing statement": {append(append([]byte(nil), dump...), []byte("\nINSERT INTO nope VALUES (1);\n")...), m}, "mismatch": {dump, wrong}} {
		if err := RestoreMySQL(ctx, clientRun, argv, "app", tc.dump, tc.m); err == nil {
			t.Fatalf("%s: success reported", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
		if got := state(); got != "2/1/1" {
			t.Fatalf("%s: database changed: %s", name, got)
		}
	}
	if err := RestoreMySQL(ctx, clientRun, argv, "app", dump, m); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "3/2/0" {
		t.Fatalf("after restore: %s", got)
	}
	if got := q("SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name LIKE 'rl\\_restore%'"); got != "0" {
		t.Fatalf("scratch left: %s", got)
	}
	q("CREATE VIEW v AS SELECT id FROM orders;")
	if err := RestoreMySQL(ctx, clientRun, argv, "app", dump, m); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("view in the lab database: %v", err)
	}
	if got := state(); got != "3/2/0" {
		t.Fatalf("after refused restore: %s", got)
	}
}
