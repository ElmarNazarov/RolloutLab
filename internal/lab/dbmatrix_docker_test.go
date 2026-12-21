package lab_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/backfill"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// Docker lab tests of the database matrix (RL-FR-11, RL-FR-13, RL-FR-20, RL-NFR-16). They need
// ROLLOUTLAB_TEST_DOCKER=1, a Docker socket, the images below present locally, and (for
// PostgreSQL) to run inside a container so the worker can join the lab network:
//
//	ROLLOUTLAB_TEST_PG_IMAGES      comma-separated PostgreSQL images (default 16.10 and 17.6)
//	ROLLOUTLAB_TEST_MYSQL_IMAGE    default mysql:8.4.6
//	ROLLOUTLAB_TEST_FLYWAY_IMAGE   default flyway/flyway:11.14.1
//	ROLLOUTLAB_TEST_ALEMBIC_IMAGE  default rolloutlab/alembic-runner:dev (deploy/runners/alembic)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func pgImages() []string {
	return strings.Split(env("ROLLOUTLAB_TEST_PG_IMAGES", "postgres:16.10-bookworm,postgres:17.6-bookworm"), ",")
}

func dockerRuntime(t *testing.T, needSelf bool) *lab.DockerRuntime {
	t.Helper()
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run")
	}
	rt, err := lab.NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if needSelf && rt.Self == "" {
		t.Skip("must run inside a container (the worker joins lab networks)")
	}
	return rt
}

// imageID resolves a local image to its immutable id (the lab accepts only pinned references).
func imageID(ctx context.Context, t *testing.T, rt *lab.DockerRuntime, ref string) string {
	t.Helper()
	ii, err := rt.C.ImageInspect(ctx, ref)
	if err != nil {
		t.Skipf("image %s not present: %v", ref, err)
	}
	return ii.ID
}

// databaseLab starts a lab whose only container is the database built by lab.Build from a
// topology database image, exactly as campaigns do.
func databaseLab(ctx context.Context, t *testing.T, rt *lab.DockerRuntime, image string) *lab.Lab {
	t.Helper()
	inv := &inventory.Inventory{Infrastructure: []inventory.TopoService{{Name: "db", Role: "database", Image: image}}}
	id := strings.NewReplacer(".", "", ":", "").Replace("it-db-" + time.Now().Format("150405.000000"))
	m, notes, err := lab.Build(id, "test", inv, map[string]string{image: imageID(ctx, t, rt, image)}, 300)
	if err != nil {
		t.Fatal(err)
	}
	if n := lab.DatabaseNotes(inv, nil); len(n) != 0 || len(lab.Unmodeled(notes)) != 0 {
		t.Fatalf("%s is expected in the certified matrix: %v %v", image, n, notes)
	}
	l, err := rt.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Down(context.Background(), l) })
	return l
}

// mysqlRun execs a fixed argv in the lab's MySQL container.
func mysqlRun(rt *lab.DockerRuntime, l *lab.Lab) labdb.ExecFunc {
	db := l.ByRole("database")
	return func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
		r, err := rt.Exec(ctx, l, db, argv, stdin)
		if err != nil {
			return nil, nil, 0, err
		}
		return r.Stdout, r.Stderr, r.ExitCode, nil
	}
}

func mysqlConn(ctx context.Context, t *testing.T, rt *lab.DockerRuntime, l *lab.Lab) *labdb.MySQLDB {
	t.Helper()
	db := l.ByRole("database")
	run := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
		r, err := rt.Exec(ctx, l, db, argv, stdin)
		if err != nil {
			return nil, nil, 0, err
		}
		return r.Stdout, r.Stderr, r.ExitCode, nil
	}
	c, err := labdb.ConnectMySQL(ctx, run, lab.MySQLClientArgv, lab.DBName, lab.LabSecretValue)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const ordersDDL = "CREATE TABLE orders (id bigint PRIMARY KEY, sku varchar(40) NOT NULL, status varchar(20));\n" +
	"INSERT INTO orders VALUES (1, 'a', 'new'), (2, 'b', NULL), (3, 'c', 'shipped');\n"

// checkOracle runs the oracle's database predicates against a live lab database.
func checkOracle(ctx context.Context, t *testing.T, db oracle.Querier) {
	t.Helper()
	acked := releases.Invariant{ID: "acked", Expect: map[string]map[string]any{"ackedPresent": {"table": "orders", "key": "id"}}}
	ok := []workload.Ack{{ID: "1", Table: "orders"}, {ID: "3", Table: "orders"}}
	if r := oracle.Evaluate(ctx, acked, oracle.Observations{Phase: "p", Ledger: ok, DB: db}); r.Status != oracle.Pass {
		t.Fatalf("acked present: %+v", r)
	}
	lost := append(ok, workload.Ack{ID: "9' OR '1'='1", Table: "orders"}, workload.Ack{ID: "7", Table: "orders"})
	if r := oracle.Evaluate(ctx, acked, oracle.Observations{Phase: "p", Ledger: lost, DB: db}); r.Status != oracle.Fail || !strings.Contains(r.Detail, "2 of 4") {
		t.Fatalf("lost writes not detected: %+v", r)
	}
	notNull := releases.Invariant{ID: "nn", Expect: map[string]map[string]any{"notNull": {"table": "orders", "column": "status"}}}
	if r := oracle.Evaluate(ctx, notNull, oracle.Observations{Phase: "p", DB: db}); r.Status != oracle.Fail {
		t.Fatalf("null status not detected: %+v", r)
	}
	unique := releases.Invariant{ID: "u", Expect: map[string]map[string]any{"unique": {"table": "orders", "columns": []any{"sku"}}}}
	if r := oracle.Evaluate(ctx, unique, oracle.Observations{Phase: "p", DB: db}); r.Status != oracle.Pass {
		t.Fatalf("unique: %+v", r)
	}
	if _, err := db.QueryReadOnly(ctx, "DELETE FROM orders"); err == nil {
		t.Fatal("oracle query could write")
	}
	rows, err := db.QueryReadOnly(ctx, "SELECT count(*) FROM orders")
	if err != nil || len(rows) != 1 || oracleCount(rows[0][0]) != 3 {
		t.Fatalf("count after refused write: %v %v", rows, err)
	}
}

// oracleCount reads an integer cell: pgx returns int16/int32/int64 by column type, the MySQL
// client a decimal string.
func oracleCount(v any) int {
	n, err := strconv.Atoi(fmt.Sprint(v))
	if err != nil {
		return -1
	}
	return n
}

// RL-NFR-16: integer cells compare equal whatever integer type the driver returns, and the
// certified image tags parse to the server major (the comparison TestDockerPostgresMatrix makes).
func TestOracleCountAndImageMajor(t *testing.T) {
	for _, v := range []any{int16(16), int32(16), int64(16), 16, "16"} {
		if oracleCount(v) != 16 {
			t.Fatalf("%T %v", v, v)
		}
	}
	if oracleCount(nil) != -1 || oracleCount("x") != -1 {
		t.Fatal("non-integers must not count")
	}
	for img, major := range map[string]int{"postgres:16.10-bookworm": 16, "postgres:17.6-bookworm": 17, "mysql:8.4.6": 8} {
		if _, v := inventory.DatabaseImage(img); oracleCount(inventory.Major(v)) != major {
			t.Fatalf("%s: major %q", img, inventory.Major(v))
		}
	}
}

// RL-FR-11, RL-FR-20, RL-NFR-16: every certified PostgreSQL image runs as the hardened lab
// database: migrations, read-only oracle predicates, acked-write ledger checks and pg_dump.
func TestDockerPostgresMatrix(t *testing.T) {
	rt := dockerRuntime(t, true)
	for _, img := range pgImages() {
		t.Run(img, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer cancel()
			l := databaseLab(ctx, t, rt, img)
			db, err := labdb.Connect(ctx, l.WorkerDSN())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.Exec(ctx, "BEGIN;\n"+ordersDDL+"COMMIT;"); err != nil {
				t.Fatal(err)
			}
			_, version := inventory.DatabaseImage(img)
			rows, err := db.QueryReadOnly(ctx, "SELECT current_setting('server_version_num')::int / 10000")
			if err != nil || len(rows) != 1 || oracleCount(rows[0][0]) != oracleCount(inventory.Major(version)) {
				t.Fatalf("server major %v, image %s: %v", rows, img, err)
			}
			checkOracle(ctx, t, db)
			r, err := rt.Exec(ctx, l, l.ByRole("database"), []string{"pg_dump", "-U", lab.DBUser, "-d", lab.DBName, "-Fc", "--no-owner"}, nil)
			if err != nil || r.ExitCode != 0 || len(r.Stdout) == 0 {
				t.Fatalf("pg_dump: %v %s", err, r.Stderr)
			}
		})
	}
}

// RL-FR-11, RL-FR-13, RL-FR-20: a MySQL 8 lab database: read-only root filesystem, migrations
// through the client, oracle predicates as the SELECT-only account, flags, snapshot and restore.
func TestDockerMySQLLab(t *testing.T) {
	rt := dockerRuntime(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	l := databaseLab(ctx, t, rt, env("ROLLOUTLAB_TEST_MYSQL_IMAGE", "mysql:8.4.6"))
	dbi := l.ByRole("database")
	if dbi.Engine != lab.EngineMySQL {
		t.Fatalf("engine %s", dbi.Engine)
	}
	if r, _ := rt.Exec(ctx, l, dbi, []string{"touch", "/etc/rl-write-test"}, nil); r != nil && r.ExitCode == 0 {
		t.Fatal("database root filesystem is writable")
	}
	c := mysqlConn(ctx, t, rt, l)
	if err := c.Exec(ctx, ordersDDL); err != nil {
		t.Fatal(err)
	}
	rows, err := c.QueryReadOnly(ctx, "SELECT VERSION()")
	if err != nil || len(rows) != 1 || !strings.HasPrefix(rows[0][0].(string), "8.") {
		t.Fatalf("version %v %v", rows, err)
	}
	checkOracle(ctx, t, c)
	if err := labdb.EnsureFlagsTable(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false} {
		if err := labdb.SetFlag(ctx, c, "new-checkout", on); err != nil {
			t.Fatal(err)
		}
	}
	if rows, err := c.QueryReadOnly(ctx, "SELECT enabled FROM rolloutlab_flags WHERE name = 'new-checkout'"); err != nil || len(rows) != 1 || rows[0][0] != "0" {
		t.Fatalf("flag %v %v", rows, err)
	}
	dump, err := rt.Exec(ctx, l, dbi, labdb.DumpArgv(lab.MySQLClientArgv(true, lab.DBName)), nil)
	if err != nil || dump.ExitCode != 0 {
		t.Fatalf("mysqldump: %v %s", err, dump.Stderr)
	}
	if err := c.Exec(ctx, "CREATE TABLE after_snapshot (id int); DELETE FROM orders WHERE id = 1;"); err != nil {
		t.Fatal(err)
	}
	m, err := labdb.MySQLManifestOf(ctx, mysqlRun(rt, l), lab.MySQLClientArgv, dump.Stdout)
	if err != nil {
		t.Fatal(err)
	}
	if err := labdb.RestoreMySQL(ctx, mysqlRun(rt, l), lab.MySQLClientArgv, lab.DBName, dump.Stdout, m); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if rows, err := c.QueryReadOnly(ctx, "SELECT count(*) FROM information_schema.tables WHERE table_schema = 'app' AND table_name = 'after_snapshot'"); err != nil || rows[0][0] != "0" {
		t.Fatalf("restore kept a table created after the snapshot: %v %v", rows, err)
	}
	if rows, err := c.QueryReadOnly(ctx, "SELECT count(*) FROM orders"); err != nil || rows[0][0] != "3" {
		t.Fatalf("restore lost rows: %v %v", rows, err)
	}
}

// runnerLeftovers counts runner containers and networks of a lab after a job.
func runnerLeftovers(ctx context.Context, t *testing.T, rt *lab.DockerRuntime, l *lab.Lab) int {
	t.Helper()
	n := 0
	cs, _ := rt.C.ContainerList(ctx, lab.LabelLab+"="+l.ID)
	for _, c := range cs {
		if c.Labels[lab.LabelRole] == "migration" {
			n++
		}
	}
	nets, _ := rt.C.NetworkList(ctx, lab.LabelLab+"="+l.ID)
	for _, nw := range nets {
		if strings.Contains(nw.Name, "-mig-") {
			n++
		}
	}
	return n
}

// columns lists the columns of orders through the engine's own client (as the lab user).
func columns(ctx context.Context, t *testing.T, rt *lab.DockerRuntime, l *lab.Lab) string {
	t.Helper()
	db := l.ByRole("database")
	q := []byte("SELECT string_agg(column_name, ',' ORDER BY column_name) FROM information_schema.columns WHERE table_name = 'orders';\n")
	argv := []string{"psql", "-U", lab.DBUser, "-d", lab.DBName, "-tA", "-v", "ON_ERROR_STOP=1", "-f", "-"}
	if db.Engine == lab.EngineMySQL {
		q = []byte("SELECT GROUP_CONCAT(column_name ORDER BY column_name) FROM information_schema.columns WHERE table_schema = 'app' AND table_name = 'orders';\n")
		argv = lab.MySQLClientArgv(false, lab.DBName)
	}
	r, err := rt.Exec(ctx, l, db, argv, q)
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("columns: %v %s", err, r.Stderr)
	}
	return strings.TrimSpace(string(r.Stdout))
}

func seedOrders(ctx context.Context, t *testing.T, rt *lab.DockerRuntime, l *lab.Lab) {
	t.Helper()
	db := l.ByRole("database")
	argv := []string{"psql", "-U", lab.DBUser, "-d", lab.DBName, "-v", "ON_ERROR_STOP=1", "-f", "-"}
	if db.Engine == lab.EngineMySQL {
		argv = lab.MySQLClientArgv(false, lab.DBName)
	}
	if r, err := rt.Exec(ctx, l, db, argv, []byte(ordersDDL)); err != nil || r.ExitCode != 0 {
		t.Fatalf("seed: %v %s", err, r.Stderr)
	}
}

// clientArgv is the lab user's client argv of the engine (SQL on stdin, unaligned output).
func clientArgv(engine string) []string {
	if engine == lab.EngineMySQL {
		return lab.MySQLClientArgv(false, lab.DBName)
	}
	return []string{"psql", "-U", lab.DBUser, "-d", lab.DBName, "-tA", "-v", "ON_ERROR_STOP=1", "-f", "-"}
}

// clientExec runs SQL as the lab user through the database's own client.
func clientExec(ctx context.Context, t *testing.T, rt *lab.DockerRuntime, l *lab.Lab, sql string) {
	t.Helper()
	db := l.ByRole("database")
	if r, err := rt.Exec(ctx, l, db, clientArgv(db.Engine), []byte(sql)); err != nil || r.ExitCode != 0 {
		t.Fatalf("exec %q: %v %s", sql, err, r.Stderr)
	}
}

// clientQuery returns the trimmed output of one query run as the lab user.
func clientQuery(ctx context.Context, t *testing.T, rt *lab.DockerRuntime, l *lab.Lab, sql string) string {
	t.Helper()
	db := l.ByRole("database")
	r, err := rt.Exec(ctx, l, db, clientArgv(db.Engine), []byte(sql+";\n"))
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("query %q: %v %s", sql, err, r.Stderr)
	}
	return strings.TrimSpace(string(r.Stdout))
}

func dbImages() []string {
	return []string{pgImages()[0], env("ROLLOUTLAB_TEST_MYSQL_IMAGE", "mysql:8.4.6")}
}

// RL-FR-13: Flyway runs in a non-root, read-only runner on a private network with the lab
// database only; a later version runs with the earlier file absent; a failing migration is
// reported, and no runner container or network is left behind.
func TestDockerFlywayRunner(t *testing.T) {
	rt := dockerRuntime(t, false)
	for _, dbImg := range dbImages() {
		t.Run(dbImg, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			image := imageID(ctx, t, rt, env("ROLLOUTLAB_TEST_FLYWAY_IMAGE", "flyway/flyway:11.14.1"))
			l := databaseLab(ctx, t, rt, dbImg)
			seedOrders(ctx, t, rt, l)
			db := l.ByRole("database")
			job := func(file, sql, version string) lab.ToolJob {
				return lab.ToolJob{Tool: lab.ToolFlyway, Image: image, Env: lab.FlywayEnv(),
					Files: map[string][]byte{"sql/" + file: []byte(sql)}, Steps: lab.FlywaySteps(db.Engine, db.Host, version)}
			}
			res, err := rt.RunTool(ctx, l, job("V3__add_shipping.sql", "ALTER TABLE orders ADD COLUMN shipping_status varchar(20);\n", "3"))
			if err != nil || !res.OK {
				t.Fatalf("flyway V3: %v %+v", err, res)
			}
			res, err = rt.RunTool(ctx, l, job("V4__drop_status.sql", "ALTER TABLE orders DROP COLUMN status;\n", "4"))
			if err != nil || !res.OK {
				t.Fatalf("flyway V4 with V3 absent: %v %+v", err, res)
			}
			if got := columns(ctx, t, rt, l); got != "id,shipping_status,sku" {
				t.Fatalf("columns after flyway: %s", got)
			}
			// A repeatable migration runs without a target version after the versioned ones.
			res, err = rt.RunTool(ctx, l, job("R__orders_view.sql", "CREATE OR REPLACE VIEW orders_v AS SELECT id, sku FROM orders;\n", ""))
			if err != nil || !res.OK {
				t.Fatalf("flyway repeatable: %v %+v", err, res)
			}
			if got := clientQuery(ctx, t, rt, l, "SELECT count(*) FROM orders_v"); got != "3" {
				t.Fatalf("repeatable view rows: %q", got)
			}
			// Undo of V4 (U4 script run as the reverse step) and the history row removed: V4 is
			// pending again and a later forward step really runs it.
			forget, err := lab.FlywayForgetSQL(db.Engine, "V4__drop_status.sql")
			if err != nil {
				t.Fatal(err)
			}
			clientExec(ctx, t, rt, l, "ALTER TABLE orders ADD COLUMN status varchar(20);\n"+forget)
			if got := columns(ctx, t, rt, l); got != "id,shipping_status,sku,status" {
				t.Fatalf("columns after undo: %s", got)
			}
			if got := clientQuery(ctx, t, rt, l, "SELECT count(*) FROM flyway_schema_history WHERE script = 'V4__drop_status.sql'"); got != "0" {
				t.Fatalf("undone version still in history: %q", got)
			}
			res, err = rt.RunTool(ctx, l, job("V4__drop_status.sql", "ALTER TABLE orders DROP COLUMN status;\n", "4"))
			if err != nil || !res.OK {
				t.Fatalf("flyway V4 after undo: %v %+v", err, res)
			}
			if got := columns(ctx, t, rt, l); got != "id,shipping_status,sku" {
				t.Fatalf("V4 skipped after undo: %s", got)
			}
			res, err = rt.RunTool(ctx, l, job("V5__broken.sql", "ALTER TABLE orders DROP COLUMN no_such_column;\n", "5"))
			if err != nil || res.OK {
				t.Fatalf("failing migration reported as success: %v %+v", err, res)
			}
			for _, st := range res.Steps {
				if strings.Contains(st.Output, lab.LabSecretValue) || strings.Contains(strings.Join(st.Argv, " "), lab.LabSecretValue) {
					t.Fatal("lab password in recorded output")
				}
			}
			if n := runnerLeftovers(ctx, t, rt, l); n != 0 {
				t.Fatalf("%d runner objects left", n)
			}
		})
	}
}

const alembicContract = `"""contract orders.status"""
from alembic import op
import sqlalchemy as sa

revision = "c3"
down_revision = "b2"
branch_labels = None
depends_on = None


def upgrade():
    op.drop_column("orders", "status")


def downgrade():
    op.add_column("orders", sa.Column("status", sa.String(20), nullable=True))
`

// RL-FR-13: Alembic runs the bundle's revision script with the platform's env.py in a non-root,
// read-only runner: stamp at the down revision, upgrade, then downgrade() restores the column.
func TestDockerAlembicRunner(t *testing.T) {
	rt := dockerRuntime(t, false)
	for _, dbImg := range dbImages() {
		t.Run(dbImg, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			image := imageID(ctx, t, rt, env("ROLLOUTLAB_TEST_ALEMBIC_IMAGE", "rolloutlab/alembic-runner:dev"))
			l := databaseLab(ctx, t, rt, dbImg)
			seedOrders(ctx, t, rt, l)
			db := l.ByRole("database")
			a := inventory.ParseAlembic(alembicContract)
			if len(a.Problems) != 0 || !a.Reversible() {
				t.Fatalf("script: %+v", a)
			}
			files := lab.AlembicFiles(db.Engine, db.Host, "c3_contract.py", []byte(alembicContract), a.StartRevisions())
			up := lab.ToolJob{Tool: lab.ToolAlembic, Image: image, Env: lab.AlembicEnv(), Files: files, Steps: lab.AlembicUpgradeSteps(a.StartRevisions(), a.Revision)}
			res, err := rt.RunTool(ctx, l, up)
			if err != nil || !res.OK {
				t.Fatalf("alembic upgrade: %v %+v", err, res)
			}
			if got := columns(ctx, t, rt, l); got != "id,sku" {
				t.Fatalf("columns after upgrade: %s", got)
			}
			down := up
			down.Steps = lab.AlembicDowngradeSteps(a.DownRevisions)
			if res, err = rt.RunTool(ctx, l, down); err != nil || !res.OK {
				t.Fatalf("alembic downgrade: %v %+v", err, res)
			}
			if got := columns(ctx, t, rt, l); got != "id,sku,status" {
				t.Fatalf("columns after downgrade: %s", got)
			}
			if n := runnerLeftovers(ctx, t, rt, l); n != 0 {
				t.Fatalf("%d runner objects left", n)
			}
		})
	}
}

// alembicMerge is a merge revision with a branch label that also depends on a revision of another
// branch: three start revisions (two heads to merge and one dependency).
const alembicMerge = `"""merge feature and main, contract orders.status"""
from alembic import op
import sqlalchemy as sa

revision = "m1"
down_revision = ("a1", "b1")
branch_labels = ("feature",)
depends_on = "d1"


def upgrade():
    op.drop_column("orders", "status")


def downgrade():
    op.add_column("orders", sa.Column("status", sa.String(20), nullable=True))
`

// RL-FR-13: an Alembic merge revision with a branch label and depends_on runs in the lab: the schema
// is stamped at every head it starts from, the merge upgrades, and downgrade() restores the column.
func TestDockerAlembicMergeRevision(t *testing.T) {
	rt := dockerRuntime(t, false)
	for _, dbImg := range dbImages() {
		t.Run(dbImg, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			image := imageID(ctx, t, rt, env("ROLLOUTLAB_TEST_ALEMBIC_IMAGE", "rolloutlab/alembic-runner:dev"))
			l := databaseLab(ctx, t, rt, dbImg)
			seedOrders(ctx, t, rt, l)
			db := l.ByRole("database")
			a := inventory.ParseAlembic(alembicMerge)
			if len(a.Problems) != 0 || len(a.StartRevisions()) != 3 {
				t.Fatalf("script: %+v", a)
			}
			up := lab.ToolJob{Tool: lab.ToolAlembic, Image: image, Env: lab.AlembicEnv(), Steps: lab.AlembicUpgradeSteps(a.StartRevisions(), a.Revision),
				Files: lab.AlembicFiles(db.Engine, db.Host, "m1_merge.py", []byte(alembicMerge), a.StartRevisions())}
			res, err := rt.RunTool(ctx, l, up)
			if err != nil || !res.OK {
				t.Fatalf("alembic merge upgrade: %v %+v", err, res)
			}
			if got := columns(ctx, t, rt, l); got != "id,sku" {
				t.Fatalf("columns after merge upgrade: %s", got)
			}
			if got := clientQuery(ctx, t, rt, l, "SELECT count(*) FROM alembic_version WHERE version_num = 'm1'"); got != "1" {
				t.Fatalf("merge revision not recorded as head: %q", got)
			}
			down := up
			down.Steps = lab.AlembicDowngradeSteps(a.DownRevisions)
			if res, err = rt.RunTool(ctx, l, down); err != nil || !res.OK {
				t.Fatalf("alembic merge downgrade: %v %+v", err, res)
			}
			if got := columns(ctx, t, rt, l); got != "id,sku,status" {
				t.Fatalf("columns after merge downgrade: %s", got)
			}
			if n := runnerLeftovers(ctx, t, rt, l); n != 0 {
				t.Fatalf("%d runner objects left", n)
			}
		})
	}
}

// RL-FR-13, RL-FR-14, RL-FR-19: the batched backfill runs on the MySQL lab database through the
// database's own client: interrupted after two batches it resumes from its checkpoint, fills every
// row (legacy NULLs through the fallback) and a re-run picks up rows written since.
func TestDockerMySQLBackfill(t *testing.T) {
	rt := dockerRuntime(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	l := databaseLab(ctx, t, rt, env("ROLLOUTLAB_TEST_MYSQL_IMAGE", "mysql:8.4.6"))
	c := mysqlConn(ctx, t, rt, l)
	if err := c.Exec(ctx, "CREATE TABLE orders_bf (id bigint AUTO_INCREMENT PRIMARY KEY, status varchar(20), shipping_status varchar(20));\n"+
		"INSERT INTO orders_bf (status) WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 40) SELECT IF(n % 10 = 0, NULL, 'new') FROM g;\n"); err != nil {
		t.Fatal(err)
	}
	d := releases.BackfillDecl{Table: "orders_bf", Key: "id", BatchSize: 7, Set: map[string]string{"shipping_status": "status"},
		NullFallback: map[string]string{"shipping_status": "legacy-unknown"}}
	rep, err := backfill.RunMySQL(ctx, c, d, backfill.Options{RunID: "bf", FailAfterBatches: 2})
	if !errors.Is(err, backfill.ErrInjected) || rep.Rows != 14 || rep.Remaining != 26 {
		t.Fatalf("interrupted: %+v %v", rep, err)
	}
	if rep, err = backfill.RunMySQL(ctx, c, d, backfill.Options{RunID: "bf"}); err != nil || !rep.Resumed || !rep.Done || rep.Rows != 40 || rep.Remaining != 0 {
		t.Fatalf("resume: %+v %v", rep, err)
	}
	if err := c.Exec(ctx, "INSERT INTO orders_bf (status) VALUES ('new'), (NULL);"); err != nil {
		t.Fatal(err)
	}
	if rep, err = backfill.RunMySQL(ctx, c, d, backfill.Options{RunID: "bf"}); err != nil || rep.Remaining != 0 {
		t.Fatalf("rerun: %+v %v", rep, err)
	}
	if rows, err := c.QueryReadOnly(ctx, "SELECT COUNT(*) FROM orders_bf WHERE shipping_status = 'legacy-unknown'"); err != nil || rows[0][0] != "5" {
		t.Fatalf("fallback rows: %v %v", rows, err)
	}
}

// RL-FR-13: a MySQL restore is atomic from the lab's point of view. A snapshot load that breaks
// midway (truncated dump, failing statement) or does not match the snapshot manifest leaves the
// lab database exactly as it was and is an error; a good restore swaps every table at once
// (tables created after the snapshot disappear, deleted rows return) and leaves no scratch
// database behind.
func TestDockerMySQLRestoreAtomic(t *testing.T) {
	rt := dockerRuntime(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	l := databaseLab(ctx, t, rt, env("ROLLOUTLAB_TEST_MYSQL_IMAGE", "mysql:8.4.6"))
	c := mysqlConn(ctx, t, rt, l)
	if err := c.Exec(ctx, ordersDDL+"CREATE TABLE items (id int PRIMARY KEY, order_id bigint, FOREIGN KEY (order_id) REFERENCES orders(id));\n"+
		"INSERT INTO items VALUES (1, 1), (2, 3);\n"); err != nil {
		t.Fatal(err)
	}
	run := mysqlRun(rt, l)
	dbi := l.ByRole("database")
	dump, err := rt.Exec(ctx, l, dbi, labdb.DumpArgv(lab.MySQLClientArgv(true, lab.DBName)), nil)
	if err != nil || dump.ExitCode != 0 {
		t.Fatalf("mysqldump: %v", err)
	}
	m, err := labdb.MySQLManifestOf(ctx, run, lab.MySQLClientArgv, dump.Stdout)
	if err != nil || len(m.Tables) != 2 {
		t.Fatalf("manifest %+v %v", m, err)
	}
	if err := c.Exec(ctx, "CREATE TABLE after_snapshot (id int); DELETE FROM items WHERE id = 2; DELETE FROM orders WHERE id = 3;"); err != nil {
		t.Fatal(err)
	}
	count := func(sql string) string {
		rows, err := c.QueryReadOnly(ctx, sql)
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: %v %v", sql, rows, err)
		}
		return fmt.Sprint(rows[0][0])
	}
	state := func() string {
		return count("SELECT COUNT(*) FROM orders") + "/" + count("SELECT COUNT(*) FROM items") + "/" +
			count("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'app' AND table_name = 'after_snapshot'")
	}
	before := state()
	if before != "2/1/1" {
		t.Fatalf("state before restores: %s", before)
	}
	half := dump.Stdout[:len(dump.Stdout)/2]
	broken := append(append([]byte(nil), dump.Stdout...), []byte("\nINSERT INTO no_such_table VALUES (1);\n")...)
	wrong := labdb.MySQLManifest{Tables: map[string]string{}}
	for k, v := range m.Tables {
		wrong.Tables[k] = v + "0"
	}
	for name, tc := range map[string]struct {
		dump []byte
		m    labdb.MySQLManifest
	}{"truncated dump": {half, m}, "statement fails midway": {broken, m}, "manifest mismatch": {dump.Stdout, wrong}} {
		if err := labdb.RestoreMySQL(ctx, run, lab.MySQLClientArgv, lab.DBName, tc.dump, tc.m); err == nil {
			t.Fatalf("%s: restore reported success", name)
		}
		if got := state(); got != before {
			t.Fatalf("%s: lab database changed by a failed restore: %s, want %s", name, got, before)
		}
	}
	if err := labdb.RestoreMySQL(ctx, run, lab.MySQLClientArgv, lab.DBName, dump.Stdout, m); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := state(); got != "3/2/0" {
		t.Fatalf("state after restore: %s", got)
	}
	if got := count("SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name LIKE 'rl\\_restore%'"); got != "0" {
		t.Fatalf("%s scratch databases left", got)
	}
	if err := c.Exec(ctx, "INSERT INTO items VALUES (3, 99);"); err == nil {
		t.Fatal("foreign key lost by the swap")
	}
	if err := c.Exec(ctx, "INSERT INTO orders VALUES (4, 'd', 'new');"); err != nil {
		t.Fatalf("lab user cannot write the restored tables: %v", err)
	}
}
