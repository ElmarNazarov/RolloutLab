package rehearsal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// Database engines and migration tools in the lab (RL-FR-11, RL-FR-13, RL-FR-20).

// dbEngine is the engine of the lab's database container.
func (s *session) dbEngine() string {
	if db := s.l.ByRole("database"); db != nil && db.Engine == lab.EngineMySQL {
		return lab.EngineMySQL
	}
	return lab.EnginePostgres
}

// DBConnector is implemented by a lab runtime that hands the worker its lab database connection
// itself (the in-memory lab runtime of tests, package rehearsaltest). It is found behind wrapping
// runtimes (Unwrap() lab.Runtime) like lab.ProxyStaller. The container runtimes do not implement it:
// the worker connects to the lab's own database container.
type DBConnector interface {
	ConnectDB(ctx context.Context, l *lab.Lab) (labdb.Conn, error)
}

// dbConnector returns the DBConnector of rt or of a runtime it wraps, or nil.
func dbConnector(rt lab.Runtime) DBConnector {
	for rt != nil {
		if c, ok := rt.(DBConnector); ok {
			return c
		}
		u, ok := rt.(interface{ Unwrap() lab.Runtime })
		if !ok {
			return nil
		}
		rt = u.Unwrap()
	}
	return nil
}

// connect opens the worker's connection to the lab database: a pgx pool for PostgreSQL, the
// database's own client (fixed argv, SQL on stdin) for MySQL.
func (s *session) connect(ctx context.Context) (labdb.Conn, error) {
	if c := dbConnector(s.env.Runtime); c != nil {
		return c.ConnectDB(ctx, s.l)
	}
	if s.dbEngine() != lab.EngineMySQL {
		dsn := s.env.DSN
		if dsn == "" {
			dsn = s.l.WorkerDSN()
		}
		return labdb.Connect(ctx, dsn)
	}
	db := s.l.ByRole("database")
	run := func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
		r, err := s.env.Runtime.Exec(ctx, s.l, db, argv, stdin)
		if err != nil {
			return nil, nil, 0, err
		}
		return r.Stdout, r.Stderr, r.ExitCode, nil
	}
	return labdb.ConnectMySQL(ctx, run, lab.MySQLClientArgv, lab.DBName, lab.LabSecretValue)
}

// execGenerated runs SQL the control plane generated (fixtures): it quotes identifiers with
// double quotes, which MySQL accepts in ANSI_QUOTES mode.
func (s *session) execGenerated(ctx context.Context, sql string) error {
	if my, ok := s.db.(*labdb.MySQLDB); ok {
		return my.ExecANSI(ctx, sql)
	}
	return s.db.Exec(ctx, sql)
}

// execStep runs approved migration SQL. PostgreSQL wraps transactional steps in one transaction;
// MySQL commits DDL implicitly, so the SQL runs as written and the step counts as
// non-transactional in the inventory (RL-FR-13).
func (s *session) execStep(ctx context.Context, sql string, transactional bool) error {
	if transactional && s.db.Dialect() == labdb.Postgres {
		sql = "BEGIN;\n" + sql + "\nCOMMIT;"
	}
	return s.db.Exec(ctx, sql)
}

// runnerImage resolves a recipe's runner (an images[].ref) to its pinned digest reference.
func (e *Env) runnerImage(r releases.RecipeDecl) (string, error) {
	im, ok := e.Registry.Images[r.Runner]
	if !ok {
		return "", domain.E(domain.CodeInvalidInput, "recipe %s: runner %s is not a declared image", r.ID, r.Runner)
	}
	if d, ok := e.Images[im.Image]; ok && d != "" {
		return d, nil
	}
	if im.Digest != "" {
		return im.Digest, nil
	}
	return "", domain.E(domain.CodeInvalidInput, "recipe %s: runner image %s is not pinned to a digest", r.ID, im.Image)
}

// toolJob builds the runner job of an alembic or flyway recipe (down selects the alembic
// downgrade). The bundle supplies only the migration file; argv, alembic.ini and env.py are
// generated, so no bundle text is ever run as a command (RL-FR-13).
func toolJob(r releases.RecipeDecl, data []byte, engine, dbHost, image string, down bool) (lab.ToolJob, error) {
	switch r.Kind {
	case lab.ToolFlyway:
		if down {
			// Flyway OSS has no undo command: the U script declared as the recipe's reversible
			// script runs as the reverse step (session.reverse).
			return lab.ToolJob{}, domain.E(domain.CodeUnsupported, "recipe %s: flyway undo runs as the recipe's reversible (U<version>) script, not through the runner", r.ID)
		}
		f, ok := releases.ParseFlywayFile(r.File)
		if !ok || f.Kind == releases.FlywayUndo {
			return lab.ToolJob{}, domain.E(domain.CodeInvalidInput, "recipe %s: %s is not a Flyway versioned or repeatable migration", r.ID, r.File)
		}
		return lab.ToolJob{Tool: lab.ToolFlyway, Image: image, Env: lab.FlywayEnv(),
			Files: map[string][]byte{"sql/" + path.Base(r.File): data}, Steps: lab.FlywaySteps(engine, dbHost, f.Version)}, nil
	case lab.ToolAlembic:
		a := inventory.ParseAlembic(string(data))
		if len(a.Problems) > 0 {
			return lab.ToolJob{}, domain.E(domain.CodeUnsupported, "recipe %s: alembic script not runnable in the lab: %s", r.ID, strings.Join(a.Problems, "; "))
		}
		if a.Revision != r.Revision {
			return lab.ToolJob{}, domain.E(domain.CodeInvalidInput, "recipe %s: revision %s does not match script revision %s", r.ID, r.Revision, a.Revision)
		}
		// Merge revisions, branch labels and depends_on: the schema is stamped at every revision
		// the step starts from (generated empty placeholders), then upgraded (RL-FR-13).
		steps := lab.AlembicUpgradeSteps(a.StartRevisions(), a.Revision)
		if down {
			steps = lab.AlembicDowngradeSteps(a.DownRevisions)
		}
		return lab.ToolJob{Tool: lab.ToolAlembic, Image: image, Env: lab.AlembicEnv(), Steps: steps,
			Files: lab.AlembicFiles(engine, dbHost, path.Base(r.File), data, a.StartRevisions())}, nil
	}
	return lab.ToolJob{}, domain.E(domain.CodeUnsupported, "recipe kind %s has no lab runner", r.Kind)
}

// runTool runs an alembic or flyway recipe in a runner container. A failing tool is a step
// failure (the migration broke); a runtime without runners is UNSUPPORTED, never skipped.
func (s *session) runTool(ctx context.Context, id string, r releases.RecipeDecl, down bool) error {
	tr, ok := s.env.Runtime.(lab.ToolRunner)
	if !ok {
		msg := fmt.Sprintf("migrate:%s: lab runtime %s cannot run %s", id, s.env.Runtime.Name(), r.Kind)
		s.trace.Unsupported = append(s.trace.Unsupported, msg)
		return domain.E(domain.CodeUnsupported, "%s", msg)
	}
	f, err := s.env.Registry.ReadFile(r.File)
	if err != nil {
		return err
	}
	image, err := s.env.runnerImage(r)
	if err != nil {
		return err
	}
	db := s.l.ByRole("database")
	if db == nil {
		return domain.E(domain.CodeInternal, "no database container")
	}
	job, err := toolJob(r, f.Data, s.dbEngine(), db.Host, image, down)
	if err != nil {
		if domain.CodeOf(err) == domain.CodeUnsupported {
			s.trace.Unsupported = append(s.trace.Unsupported, "migrate:"+id+": "+err.Error())
		}
		return err
	}
	res, err := tr.RunTool(ctx, s.l, job)
	if err != nil {
		return err
	}
	for _, st := range res.Steps {
		s.env.emit(s.trace, Event{Kind: "migration.tool", Action: "migrate:" + id, Detail: fmt.Sprintf("%s exit %d: %s", strings.Join(st.Argv[:min(len(st.Argv), 6)], " "), st.ExitCode, tailStr(st.Output, 400))})
	}
	if !res.OK {
		verb := "migration"
		if down {
			verb = "reverse"
		}
		last := res.Steps[len(res.Steps)-1]
		return &stepFailure{fmt.Sprintf("%s %s (%s) failed: exit %d: %s", verb, id, r.Kind, last.ExitCode, tailStr(last.Output, 300))}
	}
	return nil
}

// downView is the static SQL view of a recipe's reverse step, for destructive-effect checks.
// Extra lists reverse operations that could not be interpreted (destructive by default).
func downView(reg *releases.Registry, r releases.RecipeDecl) (down string, extra []string, ok bool, err error) {
	switch ad, adapted := reg.Adapted[r.ID]; {
	case r.Reversible != "":
		f, err := reg.ReadFile(r.Reversible)
		if err != nil {
			return "", nil, false, err
		}
		return string(f.Data), nil, true, nil
	case adapted && ad.Rollback != "":
		return ad.Rollback, nil, true, nil
	case r.Kind == lab.ToolAlembic:
		f, err := reg.ReadFile(r.File)
		if err != nil {
			return "", nil, false, err
		}
		a := inventory.ParseAlembic(string(f.Data))
		if a.DownOps == 0 && len(a.DownUnparsed) == 0 {
			return "", nil, false, nil
		}
		for _, u := range a.DownUnparsed {
			extra = append(extra, "unparsed: "+u)
		}
		return a.DownSQL, extra, true, nil
	}
	return "", nil, false, nil
}

// dumpKey identifies a snapshot dump.
func dumpKey(dump []byte) string {
	h := sha256.Sum256(dump)
	return hex.EncodeToString(h[:])
}

// dbExec runs a fixed argv in the lab database container.
func (s *session) dbExec() labdb.ExecFunc {
	db := s.l.ByRole("database")
	return func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
		r, err := s.env.Runtime.Exec(ctx, s.l, db, argv, stdin)
		if err != nil {
			return nil, nil, 0, err
		}
		return r.Stdout, r.Stderr, r.ExitCode, nil
	}
}

// recordMySQLManifest loads a fresh MySQL snapshot into a verification scratch database and keeps
// its manifest for the atomic restore (RL-FR-13).
func (s *session) recordMySQLManifest(ctx context.Context, dump []byte) error {
	m, err := labdb.MySQLManifestOf(ctx, s.dbExec(), lab.MySQLClientArgv, dump)
	if err != nil {
		return domain.Wrap(domain.CodeOf(err), err, "snapshot manifest")
	}
	if s.manifests == nil {
		s.manifests = map[string]labdb.MySQLManifest{}
	}
	s.manifests[dumpKey(dump)] = m
	return nil
}

// restoreMySQL restores a MySQL snapshot atomically: scratch load, verification against the
// snapshot manifest, one RENAME TABLE swap. Any failure leaves the lab database as it was.
func (s *session) restoreMySQL(ctx context.Context, dump []byte) error {
	m, ok := s.manifests[dumpKey(dump)]
	if !ok {
		return domain.E(domain.CodeInternal, "mysql restore: snapshot has no manifest")
	}
	return labdb.RestoreMySQL(ctx, s.dbExec(), lab.MySQLClientArgv, lab.DBName, dump, m)
}

// snapshotArgv and restore input per engine (logical dumps, fixed argv).
func (s *session) snapshotArgv() []string {
	if s.dbEngine() == lab.EngineMySQL {
		return labdb.DumpArgv(lab.MySQLClientArgv(true, lab.DBName))
	}
	return []string{"pg_dump", "-U", lab.DBUser, "-d", lab.DBName, "-Fc", "--no-owner"}
}

// restoreInput is the PostgreSQL restore (one transaction); MySQL restores go through
// restoreMySQL.
func (s *session) restoreInput(dump []byte) ([]string, []byte) {
	return []string{"pg_restore", "-U", lab.DBUser, "-d", lab.DBName, "--clean", "--if-exists", "--no-owner", "--single-transaction"}, dump
}

// runtimeDatabaseNotes reports a runtime profile whose database engine differs from the
// topology's: the profile was not what ran (RL-FR-11, RL-NFR-16).
func runtimeDatabaseNotes(runtime string, m lab.Manifest) []string {
	engine := ""
	for _, c := range m.Containers {
		if c.Role == "database" {
			engine = c.Engine
		}
	}
	want := ""
	switch {
	case runtime == "compose-mysql":
		want = lab.EngineMySQL
	case strings.HasPrefix(runtime, "compose-pg"):
		want = lab.EnginePostgres
	}
	if want == "" || engine == "" || engine == want {
		return nil
	}
	return []string{fmt.Sprintf(lab.UnknownNotePrefix+"database: runtime %s expects a %s database but the topology database is %s", runtime, want, engine)}
}
