package rehearsal

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// failConn is a lab connection whose statements fail.
type failConn struct{ recConn }

func (c *failConn) Exec(_ context.Context, sql string) error {
	c.execs = append(c.execs, sql)
	return errors.New("ERROR: permission denied")
}

// stopErrRuntime refuses to stop replicas.
type stopErrRuntime struct{ *fakeRuntime }

func (stopErrRuntime) StopReplica(context.Context, *lab.Lab, *lab.Instance) error {
	return errors.New("stop refused")
}

// RL-FR-11, SD-05: an empty health path probes the instance root; a health path that is not an
// absolute path on the instance is rejected before any request (INVALID_INPUT, not an unhealthy
// revision); log tails keep the end of the text.
func TestHealthProbeInputs(t *testing.T) {
	if u, err := healthURL("127.0.0.1", 8080, ""); err != nil || u != "http://127.0.0.1:8080/" {
		t.Fatalf("root probe %q %v", u, err)
	}
	if tailStr("abcdef", 3) != "def" || tailStr("ab", 3) != "ab" {
		t.Fatal("tailStr")
	}
	l := &lab.Lab{Manifest: lab.Manifest{Containers: []lab.ContainerDecl{{Name: "api-old", Role: "service", Service: "api", Version: "old", Health: "healthz"}}}}
	s := &session{env: &Env{Runtime: plainRuntime{}}, l: l, trace: &Trace{}}
	err := s.waitHealthy(context.Background(), &lab.Instance{Name: "x", Service: "api", Version: "old", Host: "127.0.0.1", Port: 1})
	var uh *unhealthyError
	if domain.CodeOf(err) != domain.CodeInvalidInput || errors.As(err, &uh) || recoveryErrStatus(err) != oracle.Inconclusive {
		t.Fatalf("relative health path: %v", err)
	}
}

// RL-NFR-10: closing a session that never got a lab still closes its connections; a session without
// a trace has no loss to record.
func TestSessionCloseWithoutLab(t *testing.T) {
	b := &fakeBroker{}
	s := &session{db: &recConn{}, broker: b}
	s.close(context.Background())
	if !b.closed {
		t.Fatal("broker not closed")
	}
	(&session{}).checkLost(context.Background())
}

// RL-FR-13, RL-FR-14, RL-FR-33: migrate distinguishes broken inputs (missing recipe or file, backfill
// recipe without a backfill: errors, never step failures) from failing approved steps (backfill
// runner and plugin SQL: step failures); a recipe kind without a runner or adapter is UNSUPPORTED.
func TestMigrateRecipeOutcomes(t *testing.T) {
	ctx := context.Background()
	var sf *stepFailure
	nontx := false
	s := toolSession(plainRuntime{}, lab.EnginePostgres,
		releases.RecipeDecl{ID: "sqlmissing", Kind: "sql", File: "db/missing.sql"},
		releases.RecipeDecl{ID: "nobf", Kind: "backfill"},
		releases.RecipeDecl{ID: "badbf", Kind: "backfill", Backfill: &releases.BackfillDecl{}},
		releases.RecipeDecl{ID: "liq", Kind: "liquibase", File: "db/changelog.xml"},
		releases.RecipeDecl{ID: "liqnt", Kind: "liquibase", File: "db/changelog2.xml", Transactional: &nontx},
		releases.RecipeDecl{ID: "other", Kind: "sqitch"},
	)
	s.env.Workload = &releases.Workload{}
	s.env.Spec.Migrations = append(s.env.Spec.Migrations, releases.MigrationRef{ID: "ghost", ApprovedRecipeRef: "r-ghost"})
	s.env.Registry.Adapted = map[string]releases.AdapterOutput{
		"liq":   {SQL: "ALTER TABLE orders ADD COLUMN note text;", Plugin: "liquibase@1"},
		"liqnt": {SQL: "CREATE INDEX CONCURRENTLY i ON orders (note);", Plugin: "liquibase@1"},
	}
	c := &recConn{dialect: labdb.Postgres}
	s.db = c

	if err := s.migrate(ctx, "ghost", 0); domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "recipe r-ghost not found") {
		t.Fatalf("missing recipe: %v", err)
	}
	if err := s.migrate(ctx, "absent", 0); domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "not in release") {
		t.Fatalf("migration not in release: %v", err)
	}
	if err := s.migrate(ctx, "sqlmissing", 0); err == nil || errors.As(err, &sf) {
		t.Fatalf("missing sql file: %v", err)
	}
	if err := s.migrate(ctx, "nobf", 0); domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "has no backfill") {
		t.Fatalf("backfill recipe without backfill: %v", err)
	}
	// The pgx runner rejects the invalid declaration before touching the database: a failed step
	// without any backfill report.
	s.db = &labdb.DB{}
	if err := s.migrate(ctx, "badbf", 0); !errors.As(err, &sf) || !strings.HasPrefix(sf.msg, "backfill badbf failed") || len(s.trace.Backfills) != 0 {
		t.Fatalf("invalid backfill on postgres: %v %v", err, s.trace.Backfills)
	}

	s.db = c
	if err := s.migrate(ctx, "liq", 0); err != nil || len(c.execs) != 1 || !strings.HasPrefix(c.execs[0], "BEGIN;") {
		t.Fatalf("adapted transactional step: %v %q", err, c.execs)
	}
	if err := s.migrate(ctx, "liqnt", 0); err != nil || len(c.execs) != 2 || strings.HasPrefix(c.execs[1], "BEGIN;") {
		t.Fatalf("adapted non-transactional step: %v %q", err, c.execs)
	}
	s.db = &failConn{recConn{dialect: labdb.Postgres}}
	if err := s.migrate(ctx, "liq", 0); !errors.As(err, &sf) || !strings.Contains(sf.msg, "migration liq (liquibase@1) failed") {
		t.Fatalf("failing adapted step: %v", err)
	}
	if err := s.migrate(ctx, "other", 0); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("recipe kind without runner: %v", err)
	}
}

// RL-FR-22, RL-FR-23, RL-FR-33: reverse steps come from the reverse script or the plugin's rollback;
// an unreadable reverse script or a reverse script on a file Flyway cannot name is an error (no
// reverse ran); a failing reverse script is a failed reverse step.
func TestReverseOutcomes(t *testing.T) {
	ctx := context.Background()
	var sf *stepFailure
	s := toolSession(plainRuntime{}, lab.EnginePostgres,
		releases.RecipeDecl{ID: "lost", Kind: "sql", File: "db/V3__contract.sql", Reversible: "db/missing_down.sql"},
		releases.RecipeDecl{ID: "liq", Kind: "liquibase", File: "db/changelog.xml"},
		releases.RecipeDecl{ID: "fw", Kind: "flyway", File: "db/contract.sql", Reversible: "db/V3__contract.sql"},
		releases.RecipeDecl{ID: "plain", Kind: "sql", File: "db/V3__contract.sql", Reversible: "db/V3__contract.sql"},
	)
	s.env.Registry.Adapted = map[string]releases.AdapterOutput{"liq": {SQL: "ALTER TABLE orders ADD COLUMN note text;", Rollback: "ALTER TABLE orders DROP COLUMN note;", Plugin: "liquibase@1"}}
	c := &recConn{dialect: labdb.Postgres}
	s.db = c
	if ok, err := s.reverse(ctx, "absent"); ok || err == nil {
		t.Fatalf("unknown migration: %v %v", ok, err)
	}
	if ok, err := s.reverse(ctx, "lost"); ok || err == nil || errors.As(err, &sf) {
		t.Fatalf("unreadable reverse script: %v %v", ok, err)
	}
	if ok, err := s.reverse(ctx, "liq"); !ok || err != nil || len(c.execs) != 1 || !strings.Contains(c.execs[0], "DROP COLUMN note") {
		t.Fatalf("plugin rollback: %v %v %q", ok, err, c.execs)
	}
	if ok, err := s.reverse(ctx, "fw"); ok || domain.CodeOf(err) != domain.CodeInvalidInput || len(c.execs) != 1 {
		t.Fatalf("flyway reverse of an unnamed file: %v %v", ok, err)
	}
	s.db = &failConn{recConn{dialect: labdb.Postgres}}
	if ok, err := s.reverse(ctx, "plain"); !ok || !errors.As(err, &sf) || !strings.Contains(sf.msg, "reverse plain failed") {
		t.Fatalf("failing reverse script: %v %v", ok, err)
	}
}

// RL-FR-17: a flag toggle the database or the flag cache refuses is an error of the step.
func TestApplyFlagErrors(t *testing.T) {
	ctx := context.Background()
	s := toolSession(plainRuntime{}, lab.EngineMySQL)
	s.flags = map[string]bool{}
	s.db = labdb.NewMySQL(func(context.Context, []string, []byte) ([]byte, []byte, int, error) {
		return nil, []byte("ERROR 1142: INSERT command denied"), 1, nil
	}, lab.MySQLClientArgv, lab.DBName)
	if err := s.apply(ctx, 1, "flag:new-checkout=on"); err == nil || s.flags["new-checkout"] {
		t.Fatalf("refused flag write: %v %v", err, s.flags)
	}
	s2 := toolSession(plainRuntime{}, lab.EnginePostgres)
	s2.flags = map[string]bool{}
	s2.db = &recConn{dialect: labdb.Postgres}
	s2.topo = newChannelTopology(cacheInv(), nil)
	s2.cache = &errCache{}
	if err := s2.apply(ctx, 1, "flag:new-shipping=false"); err == nil || !strings.Contains(err.Error(), "cache write refused") || len(eventsOf(s2.trace, "flag.toggled")) != 0 {
		t.Fatalf("refused flag mirror: %v events %+v", err, s2.trace.Events)
	}
}

// RL-FR-23, RL-NFR-06: a rollback whose new replicas cannot be stopped is a runtime error.
func TestRollbackStopFailure(t *testing.T) {
	ctx := context.Background()
	e, s := topologyEnv(t)
	if err := s.startReplica(ctx, "api", "new"); err != nil {
		t.Fatal(err)
	}
	e.Runtime = stopErrRuntime{e.Runtime.(*fakeRuntime)}
	err := s.apply(ctx, 1, "rollback:api")
	var sf *stepFailure
	if err == nil || errors.As(err, &sf) || !strings.Contains(err.Error(), "stop refused") {
		t.Fatalf("rollback stop error: %v", err)
	}
	if got := e.services(); len(got) != 1 || got[0] != "api" {
		t.Fatalf("services changed by the release: %v", got)
	}
}

// RL-FR-13, RL-NFR-06: snapshot and restore failures of the lab database are errors (never a tested
// restore): no database container, a refused exec, a failing pg_restore.
func TestSnapshotRestoreErrors(t *testing.T) {
	ctx := context.Background()
	s := toolSession(plainRuntime{}, lab.EnginePostgres)
	s.l.Instances = map[string]*lab.Instance{}
	if err := s.snapshot(ctx, 0); domain.CodeOf(err) != domain.CodeInternal {
		t.Fatalf("no database container: %v", err)
	}
	refused := toolSession(&scriptRuntime{exec: func([]string, []byte) (*lab.ExecResult, error) { return nil, errors.New("exec refused") }}, lab.EnginePostgres)
	refused.db = &recConn{dialect: labdb.Postgres}
	if err := refused.restore(ctx, []byte("dump")); err == nil || !strings.Contains(err.Error(), "exec refused") {
		t.Fatalf("refused restore exec: %v", err)
	}
	failing := toolSession(&scriptRuntime{exec: func([]string, []byte) (*lab.ExecResult, error) {
		return &lab.ExecResult{ExitCode: 1, Stderr: []byte("pg_restore: error: input file is too short")}, nil
	}}, lab.EnginePostgres)
	failing.db = &recConn{dialect: labdb.Postgres}
	if err := failing.restore(ctx, []byte("dump")); domain.CodeOf(err) != domain.CodeInternal || !strings.Contains(err.Error(), "input file is too short") || recoveryErrStatus(err) != oracle.Inconclusive {
		t.Fatalf("failing pg_restore: %v", err)
	}
}

// RL-FR-13, RL-FR-23: on PostgreSQL the worker connects with the configured DSN and a restore first
// terminates the application sessions, then runs pg_restore in the database container.
func TestPostgresRestoreTerminatesSessions(t *testing.T) {
	dsn := os.Getenv("ROLLOUTLAB_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("ROLLOUTLAB_TEST_PG_DSN not set")
	}
	ctx := fctx(t)
	rt := &scriptRuntime{exec: func([]string, []byte) (*lab.ExecResult, error) { return &lab.ExecResult{}, nil }}
	s := toolSession(rt, lab.EnginePostgres)
	s.env.DSN = dsn
	c, err := s.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, ok := c.(*labdb.DB); !ok {
		t.Fatalf("connection %T", c)
	}
	s.db = c
	if err := s.restore(ctx, []byte("dump")); err != nil || len(rt.calls) != 1 || rt.calls[0] != "pg_restore" {
		t.Fatalf("restore: %v %v", err, rt.calls)
	}
	if rows, err := c.QueryReadOnly(ctx, "SELECT 1"); err != nil || len(rows) != 1 {
		t.Fatalf("worker session must survive the restore: %v %v", rows, err)
	}
}
