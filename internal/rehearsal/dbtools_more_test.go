package rehearsal

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// scriptRuntime answers Exec in the lab database container with a scripted function.
type scriptRuntime struct {
	plainRuntime
	exec  func(argv []string, stdin []byte) (*lab.ExecResult, error)
	calls []string
}

func (r *scriptRuntime) Exec(_ context.Context, _ *lab.Lab, _ *lab.Instance, argv []string, stdin []byte) (*lab.ExecResult, error) {
	r.calls = append(r.calls, argv[0])
	return r.exec(argv, stdin)
}

// errToolRuntime has migration runners that cannot start a job.
type errToolRuntime struct{ plainRuntime }

func (errToolRuntime) RunTool(context.Context, *lab.Lab, lab.ToolJob) (*lab.ToolResult, error) {
	return nil, errors.New("runner unavailable")
}

// RL-FR-13: a runner image resolves to the release's digest pin, else the declared digest; an
// undeclared or unpinned runner is INVALID_INPUT and never runs by tag.
func TestRunnerImageResolution(t *testing.T) {
	e := &Env{Registry: &releases.Registry{Images: map[string]releases.ImageDecl{
		"tagonly":  {Ref: "tagonly", Image: "runner:1"},
		"declared": {Ref: "declared", Image: "runner:2", Digest: testDigest},
	}}, Images: map[string]string{"runner:1": ""}}
	if _, err := e.runnerImage(releases.RecipeDecl{ID: "m", Runner: "ghost"}); domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "not a declared image") {
		t.Fatalf("undeclared runner: %v", err)
	}
	if _, err := e.runnerImage(releases.RecipeDecl{ID: "m", Runner: "tagonly"}); domain.CodeOf(err) != domain.CodeInvalidInput || !strings.Contains(err.Error(), "not pinned to a digest") {
		t.Fatalf("unpinned runner: %v", err)
	}
	if d, err := e.runnerImage(releases.RecipeDecl{ID: "m", Runner: "declared"}); err != nil || d != testDigest {
		t.Fatalf("declared digest: %q %v", d, err)
	}
	if _, err := toolJob(releases.RecipeDecl{ID: "m", Kind: "sql"}, nil, lab.EnginePostgres, "db", testDigest, false); domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("sql recipe has no runner: %v", err)
	}
}

// RL-FR-13, RL-NFR-06: runner failures before the tool runs are errors of the lab or the input, not
// step failures; only shapes the lab cannot run are recorded as UNSUPPORTED; a failing downgrade is a
// failed reverse step.
func TestRunToolErrorPaths(t *testing.T) {
	ctx := context.Background()
	var sf *stepFailure

	missing := alembicRecipe
	missing.File = "alembic/versions/missing.py"
	s := toolSession(&toolRuntime{}, lab.EnginePostgres, missing)
	if err := s.runTool(ctx, "m3", missing, false); err == nil || errors.As(err, &sf) || len(s.trace.Unsupported) != 0 {
		t.Fatalf("missing migration file: %v %v", err, s.trace.Unsupported)
	}

	s = toolSession(&toolRuntime{}, lab.EnginePostgres, alembicRecipe)
	s.l.Instances = map[string]*lab.Instance{}
	if err := s.runTool(ctx, "m3", alembicRecipe, false); domain.CodeOf(err) != domain.CodeInternal {
		t.Fatalf("no database container: %v", err)
	}

	wrongRev := alembicRecipe
	wrongRev.Revision = "c9"
	s = toolSession(&toolRuntime{}, lab.EnginePostgres, wrongRev)
	if err := s.runTool(ctx, "m3", wrongRev, false); domain.CodeOf(err) != domain.CodeInvalidInput || len(s.trace.Unsupported) != 0 {
		t.Fatalf("revision mismatch: %v %v", err, s.trace.Unsupported)
	}

	s = toolSession(&toolRuntime{}, lab.EnginePostgres, flywayRecipe)
	if err := s.runTool(ctx, "m4", flywayRecipe, true); domain.CodeOf(err) != domain.CodeUnsupported || len(s.trace.Unsupported) != 1 || !strings.HasPrefix(s.trace.Unsupported[0], "migrate:m4: ") {
		t.Fatalf("flyway undo through the runner: %v %v", err, s.trace.Unsupported)
	}

	s = toolSession(errToolRuntime{}, lab.EnginePostgres, alembicRecipe)
	if err := s.migrate(ctx, "m3", 0); err == nil || errors.As(err, &sf) || !strings.Contains(err.Error(), "runner unavailable") || recoveryErrStatus(err) != "INCONCLUSIVE" {
		t.Fatalf("runner error: %v", err)
	}

	rt := &toolRuntime{res: &lab.ToolResult{OK: false, Steps: []lab.ToolStep{{Argv: []string{"alembic", "downgrade"}, ExitCode: 3, Output: "cannot add column"}}}}
	s = toolSession(rt, lab.EnginePostgres, alembicRecipe)
	ok, err := s.reverse(ctx, "m3")
	if !ok || !errors.As(err, &sf) || sf.msg != "reverse m3 (alembic) failed: exit 3: cannot add column" {
		t.Fatalf("failing downgrade: %v %v", ok, err)
	}
}

// RL-FR-23: the static reverse view fails on unreadable reverse scripts and alembic files; an alembic
// recipe without downgrade operations has no reverse step.
func TestDownViewErrors(t *testing.T) {
	s := toolSession(plainRuntime{}, lab.EnginePostgres)
	reg := s.env.Registry
	if _, _, _, err := downView(reg, releases.RecipeDecl{ID: "m", Kind: "sql", Reversible: "db/missing_down.sql"}); err == nil {
		t.Fatal("unreadable reverse script")
	}
	if _, _, _, err := downView(reg, releases.RecipeDecl{ID: "m", Kind: "alembic", File: "alembic/versions/missing.py"}); err == nil {
		t.Fatal("unreadable alembic file")
	}
	reg.Files["alembic/versions/d4.py"] = releases.File{Path: "alembic/versions/d4.py", Data: []byte("revision = 'd4'\ndown_revision = 'c3'\n\ndef upgrade():\n    op.drop_column('orders', 'x')\n\ndef downgrade():\n    pass\n")}
	if down, extra, ok, err := downView(reg, releases.RecipeDecl{ID: "m", Kind: "alembic", File: "alembic/versions/d4.py"}); ok || err != nil || down != "" || len(extra) != 0 {
		t.Fatalf("empty downgrade: %q %v %v %v", down, extra, ok, err)
	}
	if n := runtimeDatabaseNotes("kind", lab.Manifest{Containers: []lab.ContainerDecl{{Role: "database", Engine: lab.EngineMySQL}}}); n != nil {
		t.Fatalf("a runtime profile without a database promise: %v", n)
	}
}

// RL-FR-13: a MySQL lab is reached through the database's own client (fixed argv, SQL on stdin) and
// generated fixture SQL runs in ANSI_QUOTES mode; an unreachable database or a cancelled run fails
// the connection; a PostgreSQL lab without a DSN override connects to its own container.
func TestConnectLabDatabase(t *testing.T) {
	ctx := context.Background()
	er := &execRuntime{}
	s := toolSession(er, lab.EngineMySQL)
	c, err := s.connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.(*labdb.MySQLDB); !ok || er.calls == 0 {
		t.Fatalf("mysql connection %T after %d execs", c, er.calls)
	}
	s.db = c
	before := er.calls
	if err := s.execGenerated(ctx, `INSERT INTO "orders" VALUES (1)`); err != nil || er.calls <= before || !strings.Contains(er.stdins[len(er.stdins)-1], "ANSI_QUOTES") {
		t.Fatalf("generated SQL on mysql: %v %v", err, er.stdins[before:])
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	down := toolSession(&scriptRuntime{exec: func([]string, []byte) (*lab.ExecResult, error) { return nil, errors.New("container gone") }}, lab.EngineMySQL)
	if _, err := down.connect(cctx); err == nil {
		t.Fatal("unreachable mysql connected")
	}
	pg := toolSession(plainRuntime{}, lab.EnginePostgres)
	pg.l.Instances["db"].Host = "127.0.0.1"
	if _, err := pg.connect(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("postgres connect with a cancelled run: %v", err)
	}
}

// RL-FR-13: a MySQL snapshot records the manifest of its verified scratch load (kept per dump); a
// snapshot whose manifest cannot be built is not kept, so no restore can use it.
func TestMySQLSnapshotManifest(t *testing.T) {
	ctx := context.Background()
	ok := &scriptRuntime{exec: func(argv []string, _ []byte) (*lab.ExecResult, error) {
		if argv[0] == "mysqldump" {
			return &lab.ExecResult{Stdout: []byte("CREATE TABLE t (id int);")}, nil
		}
		return &lab.ExecResult{}, nil
	}}
	s := toolSession(ok, lab.EngineMySQL)
	s.trace.Snapshots, s.trace.SnapshotAt = map[int][]byte{}, map[int]time.Time{}
	if err := s.snapshot(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if string(s.trace.Snapshots[1]) != "CREATE TABLE t (id int);" || len(s.manifests) != 1 {
		t.Fatalf("snapshot %q manifests %d", s.trace.Snapshots[1], len(s.manifests))
	}
	if err := s.recordMySQLManifest(ctx, []byte("other dump")); err != nil || len(s.manifests) != 2 {
		t.Fatalf("second manifest: %v %d", err, len(s.manifests))
	}

	bad := &scriptRuntime{exec: func(argv []string, _ []byte) (*lab.ExecResult, error) {
		if argv[0] == "mysqldump" {
			return &lab.ExecResult{Stdout: []byte("dump")}, nil
		}
		return nil, errors.New("scratch load refused")
	}}
	s = toolSession(bad, lab.EngineMySQL)
	s.trace.Snapshots, s.trace.SnapshotAt = map[int][]byte{}, map[int]time.Time{}
	if err := s.snapshot(ctx, 2); err == nil || !strings.Contains(err.Error(), "snapshot manifest") || s.trace.Snapshots[2] != nil {
		t.Fatalf("manifest failure: %v snapshots %v", err, s.trace.Snapshots)
	}
}
