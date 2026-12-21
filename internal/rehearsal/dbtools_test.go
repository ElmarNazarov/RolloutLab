package rehearsal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

const testDigest = "sha256:00000000000000000000000000000000000000000000000000000000000000aa"

const alembicScript = "revision = 'c3'\ndown_revision = 'b2'\n\ndef upgrade():\n    op.drop_column('orders', 'status')\n\n" +
	"def downgrade():\n    op.add_column('orders', sa.Column('status', sa.Text()))\n"

// plainRuntime is a lab runtime without migration runners.
type plainRuntime struct{ lab.Runtime }

func (plainRuntime) Name() string { return "plain" }

// toolRuntime records runner jobs and answers with a fixed result.
type toolRuntime struct {
	plainRuntime
	jobs []lab.ToolJob
	res  *lab.ToolResult
}

func (t *toolRuntime) RunTool(ctx context.Context, l *lab.Lab, job lab.ToolJob) (*lab.ToolResult, error) {
	if err := job.Validate(); err != nil {
		return nil, err
	}
	t.jobs = append(t.jobs, job)
	return t.res, nil
}

func toolSession(rt lab.Runtime, engine string, recipes ...releases.RecipeDecl) *session {
	reg := &releases.Registry{Files: map[string]releases.File{
		"alembic/versions/c3_contract.py": {Path: "alembic/versions/c3_contract.py", Data: []byte(alembicScript)},
		"db/V3__contract.sql":             {Path: "db/V3__contract.sql", Data: []byte("ALTER TABLE orders DROP COLUMN status;")},
	}, Images: map[string]releases.ImageDecl{
		"alembic": {Ref: "alembic", Image: "example/alembic-runner:1"},
		"flyway":  {Ref: "flyway", Image: "flyway/flyway:11.14.1"},
	}, Recipes: map[string]releases.RecipeDecl{}}
	spec := releases.ReleaseSpec{}
	for _, r := range recipes {
		reg.Recipes[r.ID] = r
		spec.Migrations = append(spec.Migrations, releases.MigrationRef{ID: r.ID, ApprovedRecipeRef: r.ID})
	}
	env := &Env{Runtime: rt, Registry: reg, Spec: spec, Images: map[string]string{"example/alembic-runner:1": testDigest, "flyway/flyway:11.14.1": testDigest}}
	l := &lab.Lab{ID: "l1", Instances: map[string]*lab.Instance{"db": {Name: "rl-l1-db", Role: "database", Host: "rl-l1-db", Engine: engine}}}
	return &session{env: env, l: l, trace: &Trace{LabID: "l1"}}
}

var (
	alembicRecipe = releases.RecipeDecl{ID: "m3", Kind: "alembic", File: "alembic/versions/c3_contract.py", Revision: "c3", Runner: "alembic"}
	flywayRecipe  = releases.RecipeDecl{ID: "m4", Kind: "flyway", File: "db/V3__contract.sql", Runner: "flyway"}
)

// RL-FR-13: alembic and flyway recipes become fixed runner jobs; the bundle contributes only the
// migration file, and shapes the lab cannot run are UNSUPPORTED or INVALID_INPUT, never run.
func TestToolJobFromRecipe(t *testing.T) {
	j, err := toolJob(flywayRecipe, []byte("x"), lab.EngineMySQL, "rl-l1-db", testDigest, false)
	if err != nil || j.Tool != lab.ToolFlyway || string(j.Files["sql/V3__contract.sql"]) != "x" || !slices.Contains(j.Steps[0], "-target=3") || j.Validate() != nil {
		t.Fatalf("flyway job %+v %v", j, err)
	}
	if _, err := toolJob(flywayRecipe, nil, lab.EnginePostgres, "h", testDigest, true); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("flyway undo: %v", err)
	}
	bad := flywayRecipe
	bad.File = "db/contract.sql"
	if _, err := toolJob(bad, nil, lab.EnginePostgres, "h", testDigest, false); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("unversioned flyway file: %v", err)
	}
	j, err = toolJob(alembicRecipe, []byte(alembicScript), lab.EnginePostgres, "rl-l1-db", testDigest, false)
	if err != nil || len(j.Steps) != 2 || j.Steps[1][4] != "c3" || j.Files["versions/rl_base_b2.py"] == nil || j.Validate() != nil {
		t.Fatalf("alembic job %+v %v", j, err)
	}
	if d, _ := toolJob(alembicRecipe, []byte(alembicScript), lab.EnginePostgres, "h", testDigest, true); d.Steps[0][3] != "downgrade" || d.Steps[0][4] != "b2" {
		t.Fatalf("alembic downgrade %v", d.Steps)
	}
	if _, err := toolJob(alembicRecipe, []byte("revision = 'c3'\ndown_revision = compute()\n\ndef upgrade():\n    op.drop_table('x')\n"), lab.EnginePostgres, "h", testDigest, false); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("non-literal down revision: %v", err)
	}
	merge := []byte("revision = 'c3'\ndown_revision = ('a1', 'b1')\nbranch_labels = ('feature',)\ndepends_on = 'd1'\n\ndef upgrade():\n    op.drop_table('x')\n\n" +
		"def downgrade():\n    op.create_table('x', sa.Column('id', sa.Integer()))\n")
	j, err = toolJob(alembicRecipe, merge, lab.EnginePostgres, "h", testDigest, false)
	if err != nil || !slices.Equal(j.Steps[0][3:], []string{"stamp", "--purge", "a1", "b1", "d1"}) || j.Files["versions/rl_base_d1.py"] == nil || j.Validate() != nil {
		t.Fatalf("merge job %+v %v", j, err)
	}
	if d, _ := toolJob(alembicRecipe, merge, lab.EnginePostgres, "h", testDigest, true); !slices.Equal(d.Steps[0][3:], []string{"downgrade", "a1"}) {
		t.Fatalf("merge downgrade %v", d.Steps)
	}
	rep := flywayRecipe
	rep.File = "db/R__orders_view.sql"
	if j, err := toolJob(rep, []byte("x"), lab.EnginePostgres, "h", testDigest, false); err != nil || j.Files["sql/R__orders_view.sql"] == nil ||
		slices.ContainsFunc(j.Steps[0], func(a string) bool { return strings.HasPrefix(a, "-target") }) {
		t.Fatalf("repeatable flyway job %+v %v", j, err)
	}
	undo := flywayRecipe
	undo.File = "db/U3__contract.sql"
	if _, err := toolJob(undo, nil, lab.EnginePostgres, "h", testDigest, false); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("undo script as forward step: %v", err)
	}
	wrong := alembicRecipe
	wrong.Revision = "zz"
	if _, err := toolJob(wrong, []byte(alembicScript), lab.EnginePostgres, "h", testDigest, false); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("revision mismatch: %v", err)
	}
}

// RL-FR-13, RL-NFR-06: a runtime without runners reports the step UNSUPPORTED (never skipped as
// done); a failing tool is a step failure; a passing tool emits its steps.
func TestRunToolOutcomes(t *testing.T) {
	ctx := context.Background()
	s := toolSession(plainRuntime{}, lab.EnginePostgres, alembicRecipe)
	if err := s.migrate(ctx, "m3", 0); domain.CodeOf(err) != domain.CodeUnsupported || len(s.trace.Unsupported) != 1 {
		t.Fatalf("no runner: %v %v", err, s.trace.Unsupported)
	}
	rt := &toolRuntime{res: &lab.ToolResult{OK: false, Steps: []lab.ToolStep{{Argv: []string{"flyway", "migrate"}, ExitCode: 1, Output: "ERROR: column does not exist"}}}}
	s = toolSession(rt, lab.EngineMySQL, flywayRecipe)
	var sf *stepFailure
	if err := s.migrate(ctx, "m4", 0); !errors.As(err, &sf) || !strings.Contains(sf.msg, "column does not exist") {
		t.Fatalf("failing tool: %v", err)
	}
	if len(rt.jobs) != 1 || rt.jobs[0].Image != testDigest || !strings.Contains(strings.Join(rt.jobs[0].Steps[0], " "), "jdbc:mysql://rl-l1-db:3306/app") {
		t.Fatalf("job %+v", rt.jobs)
	}
	rt.res = &lab.ToolResult{OK: true, Steps: []lab.ToolStep{{Argv: []string{"alembic", "upgrade"}, Output: "ok"}}}
	s = toolSession(rt, lab.EnginePostgres, alembicRecipe)
	if err := s.migrate(ctx, "m3", 0); err != nil {
		t.Fatal(err)
	}
	if len(s.trace.Events) != 1 || s.trace.Events[0].Kind != "migration.tool" {
		t.Fatalf("events %+v", s.trace.Events)
	}
	ok, err := s.reverse(ctx, "m3")
	if !ok || err != nil || rt.jobs[len(rt.jobs)-1].Steps[0][3] != "downgrade" {
		t.Fatalf("alembic reverse: %v %v", ok, err)
	}
	unpinned := alembicRecipe
	unpinned.Runner = "ghost"
	s = toolSession(rt, lab.EnginePostgres, unpinned)
	if err := s.migrate(ctx, "m3", 0); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("undeclared runner: %v", err)
	}
}

// execRuntime records execs in the database container and answers them with empty output.
type execRuntime struct {
	plainRuntime
	calls  int
	stdins []string
}

func (e *execRuntime) Exec(_ context.Context, _ *lab.Lab, _ *lab.Instance, _ []string, stdin []byte) (*lab.ExecResult, error) {
	e.calls++
	e.stdins = append(e.stdins, string(stdin))
	return &lab.ExecResult{}, nil
}

// recConn records the SQL a session executes.
type recConn struct {
	dialect string
	execs   []string
}

func (c *recConn) Dialect() string { return c.dialect }
func (c *recConn) Exec(_ context.Context, sql string) error {
	c.execs = append(c.execs, sql)
	return nil
}
func (c *recConn) QueryReadOnly(context.Context, string, ...any) ([][]any, error) {
	return nil, nil
}
func (c *recConn) Close() {}

// RL-FR-13, RL-FR-22: a flyway recipe's U-prefixed undo script is its reverse step; the undone
// script leaves Flyway's schema history in the same transaction (PostgreSQL), so a later forward
// step runs the version again instead of skipping it.
func TestFlywayUndoReverse(t *testing.T) {
	for _, engine := range []string{lab.EnginePostgres, lab.EngineMySQL} {
		r := flywayRecipe
		r.Reversible = "db/U3__contract.sql"
		s := toolSession(&toolRuntime{}, engine, r)
		s.env.Registry.Files["db/U3__contract.sql"] = releases.File{Path: "db/U3__contract.sql", Data: []byte("ALTER TABLE orders ADD COLUMN status text;")}
		c := &recConn{dialect: map[string]string{lab.EnginePostgres: labdb.Postgres, lab.EngineMySQL: labdb.MySQL}[engine]}
		s.db = c
		ok, err := s.reverse(context.Background(), "m4")
		if !ok || err != nil || len(c.execs) != 1 {
			t.Fatalf("%s: undo %v %v %v", engine, ok, err, c.execs)
		}
		sql := c.execs[0]
		forget, _ := lab.FlywayForgetSQL(engine, r.File)
		if !strings.Contains(sql, "ADD COLUMN status") || !strings.Contains(sql, forget) || strings.Index(sql, "ADD COLUMN") > strings.Index(sql, forget) {
			t.Fatalf("%s: undo SQL %q", engine, sql)
		}
		if engine == lab.EnginePostgres && (!strings.HasPrefix(sql, "BEGIN;") || !strings.HasSuffix(sql, "COMMIT;")) {
			t.Fatalf("postgres undo is not one transaction: %q", sql)
		}
	}
	// A flyway recipe without a reverse script has no reverse step.
	s := toolSession(&toolRuntime{}, lab.EnginePostgres, flywayRecipe)
	s.db = &recConn{dialect: labdb.Postgres}
	if ok, err := s.reverse(context.Background(), "m4"); ok || err != nil {
		t.Fatalf("flyway without reverse script: %v %v", ok, err)
	}
}

// RL-FR-23: an alembic downgrade is analysed for destructive effects like a reverse script; an
// uninterpreted downgrade operation counts as destructive.
func TestDownViewAlembic(t *testing.T) {
	s := toolSession(plainRuntime{}, lab.EnginePostgres)
	down, extra, ok, err := downView(s.env.Registry, alembicRecipe)
	if err != nil || !ok || len(extra) != 0 || !strings.Contains(down, "ADD COLUMN status") {
		t.Fatalf("down view %q %v %v %v", down, extra, ok, err)
	}
	s.env.Registry.Files["alembic/versions/c3_contract.py"] = releases.File{Path: "alembic/versions/c3_contract.py",
		Data: []byte("revision = 'c3'\ndown_revision = 'b2'\n\ndef upgrade():\n    op.drop_table('x')\n\ndef downgrade():\n    cleanup()\n")}
	if _, extra, ok, _ := downView(s.env.Registry, alembicRecipe); !ok || len(extra) != 1 || !strings.HasPrefix(extra[0], "unparsed:") {
		t.Fatalf("uninterpreted downgrade: %v %v", extra, ok)
	}
	s = toolSession(&toolRuntime{}, lab.EnginePostgres, alembicRecipe)
	s.env.Registry.Files["alembic/versions/c3_contract.py"] = releases.File{Path: "alembic/versions/c3_contract.py",
		Data: []byte("revision = 'c3'\ndown_revision = 'b2'\n\ndef upgrade():\n    op.drop_table('x')\n\ndef downgrade():\n    cleanup()\n")}
	if ok, err := s.reverse(context.Background(), "m3"); ok || err != nil {
		t.Fatalf("uninterpreted downgrade must not run as a reverse step: %v %v", ok, err)
	}
}

// RL-FR-13, RL-FR-14: MySQL labs snapshot with mysqldump and restore into a recreated database;
// backfill recipes run through the MySQL batched runner (an interrupted backfill resumes); a
// connection without a backfill runner is UNSUPPORTED, never silently skipped.
func TestMySQLSessionPaths(t *testing.T) {
	bf := releases.RecipeDecl{ID: "m2", Kind: "backfill", Backfill: &releases.BackfillDecl{Table: "orders", Key: "id", Set: map[string]string{"a": "b"}}}
	s := toolSession(plainRuntime{}, lab.EngineMySQL, bf)
	if s.snapshotArgv()[0] != "mysqldump" {
		t.Fatalf("snapshot %v", s.snapshotArgv())
	}
	// A MySQL restore needs the manifest its snapshot recorded; without one nothing is executed.
	er := &execRuntime{}
	ms := toolSession(er, lab.EngineMySQL)
	if err := ms.restore(context.Background(), []byte("dump")); domain.CodeOf(err) != domain.CodeInternal || er.calls != 0 {
		t.Fatalf("restore without manifest: %v (%d execs)", err, er.calls)
	}
	ms.manifests = map[string]labdb.MySQLManifest{dumpKey([]byte("dump")): {Tables: map[string]string{}}}
	if err := ms.restore(context.Background(), []byte("dump")); err != nil || er.calls == 0 || !strings.HasPrefix(er.stdins[0], "DROP DATABASE IF EXISTS `"+labdb.RestoreScratch+"`") {
		t.Fatalf("restore with manifest: %v %v", err, er.stdins)
	}
	batches := 0
	var scripts []string
	s.db = labdb.NewMySQL(func(_ context.Context, _ []string, stdin []byte) ([]byte, []byte, int, error) {
		sql := string(stdin)
		scripts = append(scripts, sql)
		switch {
		case strings.Contains(sql, "information_schema.columns"):
			return []byte("bigint\tbigint\tNULL\tNULL\n"), nil, 0, nil
		case strings.Contains(sql, "SELECT last_key IS NULL") && batches > 0:
			return []byte("0\t34\t1\t2\t0\n"), nil, 0, nil
		case strings.Contains(sql, "START TRANSACTION"):
			batches++
			if batches == 1 {
				return []byte("2\t" + "34" + "\n"), nil, 0, nil
			}
			return []byte("0\t\n"), nil, 0, nil
		case strings.Contains(sql, "SELECT COUNT(*)"):
			return []byte("0\n"), nil, 0, nil
		}
		return nil, nil, 0, nil
	}, lab.MySQLClientArgv, lab.DBName)
	s.env.Workload = &releases.Workload{Faults: []releases.FaultSpec{{ID: "f1", Kind: "partialBackfill", Target: "m2", AfterBatches: 1}}}
	if err := s.migrate(context.Background(), "m2", 0); err != nil || len(s.trace.Unsupported) != 0 {
		t.Fatalf("mysql backfill: %v %v", err, s.trace.Unsupported)
	}
	if len(s.trace.Backfills) != 2 || !s.trace.Backfills[0].Interrupted || !s.trace.Backfills[1].Done || !s.trace.Backfills[1].Resumed || s.trace.Backfills[1].Rows != 2 ||
		!strings.Contains(scripts[len(scripts)-2], "SET @rl_last = CONVERT(X'34' USING utf8mb4)") {
		t.Fatalf("mysql backfill reports %+v", s.trace.Backfills)
	}
	s.db = &recConn{dialect: "other"}
	if err := s.migrate(context.Background(), "m2", 0); domain.CodeOf(err) != domain.CodeUnsupported || len(s.trace.Unsupported) != 1 {
		t.Fatalf("backfill without a runner: %v %v", err, s.trace.Unsupported)
	}
	if pg := toolSession(plainRuntime{}, lab.EnginePostgres); pg.snapshotArgv()[0] != "pg_dump" {
		t.Fatal("postgres snapshot")
	}
}

// RL-FR-11, RL-NFR-16: a runtime profile naming another database engine than the topology's is an
// UNKNOWN note (the profile did not run as named).
func TestRuntimeDatabaseNotes(t *testing.T) {
	m := lab.Manifest{Containers: []lab.ContainerDecl{{Name: "mysql", Role: "database", Engine: lab.EngineMySQL}}}
	if n := runtimeDatabaseNotes("compose-pg", m); len(n) != 1 || len(lab.Unmodeled(n)) != 1 {
		t.Fatalf("compose-pg on mysql: %v", n)
	}
	if n := runtimeDatabaseNotes("compose-mysql", m); len(n) != 0 {
		t.Fatalf("compose-mysql on mysql: %v", n)
	}
	m.Containers[0].Engine = lab.EnginePostgres
	if n := runtimeDatabaseNotes("compose-mysql", m); len(n) != 1 {
		t.Fatalf("compose-mysql on postgres: %v", n)
	}
	if n := runtimeDatabaseNotes("compose-pg-rabbitmq", m); len(n) != 0 {
		t.Fatalf("compose-pg-rabbitmq on postgres: %v", n)
	}
}
