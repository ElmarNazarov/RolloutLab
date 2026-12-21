package labdb

import "context"

// SQL dialects of lab databases (RL-FR-13, RL-FR-20).
const (
	Postgres = "postgres"
	MySQL    = "mysql"
)

// Conn is the worker's view of a lab database, whatever its engine: Exec applies approved SQL,
// QueryReadOnly evaluates oracle predicates without the ability to write.
type Conn interface {
	Dialect() string
	Exec(ctx context.Context, sql string) error
	QueryReadOnly(ctx context.Context, sql string, args ...any) ([][]any, error)
	Close()
}

// Dialect of a PostgreSQL lab database.
func (d *DB) Dialect() string { return Postgres }

var (
	_ Conn = (*DB)(nil)
	_ Conn = (*MySQLDB)(nil)
)

// EnsureFlagsTable creates the lab feature-flag table in the engine's dialect.
func EnsureFlagsTable(ctx context.Context, c Conn) error {
	if c.Dialect() == MySQL {
		return c.Exec(ctx, "CREATE TABLE IF NOT EXISTS rolloutlab_flags (name varchar(255) PRIMARY KEY, enabled boolean NOT NULL)")
	}
	return c.Exec(ctx, "CREATE TABLE IF NOT EXISTS rolloutlab_flags (name text PRIMARY KEY, enabled boolean NOT NULL)")
}

// SetFlag upserts one flag. Names never reach SQL text unescaped: PostgreSQL binds them as
// parameters, MySQL gets them as hex literals.
func SetFlag(ctx context.Context, c Conn, name string, on bool) error {
	switch d := c.(type) {
	case *DB:
		_, err := d.ExecParams(ctx, "INSERT INTO rolloutlab_flags VALUES ($1, $2) ON CONFLICT (name) DO UPDATE SET enabled = EXCLUDED.enabled", name, on)
		return err
	case *MySQLDB:
		v := "FALSE"
		if on {
			v = "TRUE"
		}
		return d.Exec(ctx, "INSERT INTO rolloutlab_flags (name, enabled) VALUES (CONVERT("+HexLiteral(name)+" USING utf8mb4), "+v+") AS n ON DUPLICATE KEY UPDATE enabled = n.enabled")
	}
	return nil
}
