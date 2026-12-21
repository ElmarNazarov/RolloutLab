package lab

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// Database engines the launcher drives (RL-FR-11, RL-FR-13, RL-NFR-16).
const (
	EnginePostgres = "postgres"
	EngineMySQL    = "mysql"
)

// DBHostMySQL is the in-lab name of a MySQL lab database (DBHost names a PostgreSQL one).
const DBHostMySQL = "mysql"

// CertifiedDatabases are the database engines and major versions the lab matrix tests. Any other
// version still runs, but the lab reports an UNKNOWN note so no TESTED_PASS claims it (RL-NFR-16).
var CertifiedDatabases = map[string][]string{EnginePostgres: {"16", "17"}, EngineMySQL: {"8"}}

func certified(engine, major string) bool {
	for _, m := range CertifiedDatabases[engine] {
		if m == major {
			return true
		}
	}
	return false
}

// databaseEngine maps a topology database image to the lab engine, or an error note for engines
// the lab has no implementation for.
func databaseEngine(image string) (string, error) {
	switch e, _ := inventory.DatabaseImage(image); e {
	case EnginePostgres, EngineMySQL:
		return e, nil
	case "":
		// Images labelled as databases without a known repository name keep the historical
		// PostgreSQL behaviour; DatabaseNotes reports them as outside the certified matrix.
		return EnginePostgres, nil
	default:
		return "", fmt.Errorf("database engine %s (image %s) has no lab implementation (supported: postgres, mysql)", e, image)
	}
}

// DatabaseNotes compares the topology database image with the certified lab matrix and with the
// engine and version the project declares. Every mismatch is an UNKNOWN note: the run is real, but
// evidence must not claim a database profile that was not certified or not the declared one.
func DatabaseNotes(inv *inventory.Inventory, declared *releases.DatabaseDecl) []string {
	var notes []string
	for _, s := range inv.Infrastructure {
		if s.Role != "database" {
			continue
		}
		engine, version := inventory.DatabaseImage(s.Image)
		major := inventory.Major(version)
		switch {
		case engine == "":
			notes = append(notes, fmt.Sprintf(UnknownNotePrefix+"database %s: image %s is not a recognised postgres or mysql image; the lab runs it as PostgreSQL outside the certified matrix", s.Name, s.Image))
		case major == "":
			notes = append(notes, fmt.Sprintf(UnknownNotePrefix+"database %s: image %s carries no version tag; the certified matrix (%s) cannot be checked", s.Name, s.Image, matrixText()))
		case !certified(engine, major):
			notes = append(notes, fmt.Sprintf(UnknownNotePrefix+"database %s: %s %s is outside the certified lab matrix (%s)", s.Name, engine, version, matrixText()))
		}
		if declared != nil && engine != "" {
			if declared.Engine != engine {
				notes = append(notes, fmt.Sprintf(UnknownNotePrefix+"database %s: project declares %s but the topology image %s is %s", s.Name, declared.Engine, s.Image, engine))
			} else if major != "" && inventory.Major(declared.Version) != major {
				notes = append(notes, fmt.Sprintf(UnknownNotePrefix+"database %s: project declares %s %s but the topology image %s is %s", s.Name, declared.Engine, declared.Version, s.Image, version))
			}
		}
	}
	return notes
}

func matrixText() string {
	var parts []string
	for _, e := range []string{EnginePostgres, EngineMySQL} {
		parts = append(parts, e+" "+strings.Join(CertifiedDatabases[e], ", "))
	}
	return strings.Join(parts, "; ")
}

// mysqlDSN is the URL services use for a MySQL lab database: the repository scheme is kept
// (mysql, mysql+pymysql, ...), host, port, database and identity are the lab's own.
func mysqlDSN(scheme, host string) string {
	if scheme == "" {
		scheme = "mysql"
	}
	return (&url.URL{Scheme: scheme, User: url.UserPassword(DBUser, LabSecretValue), Host: host + ":3306", Path: DBName}).String()
}

// databaseDecl fills the lab database container for an engine: a fixed ephemeral identity,
// durability off (the data directory is a size-capped tmpfs) and the engine's port.
func databaseDecl(c *ContainerDecl, engine string) {
	c.MemoryMB = 2048 // the data directory lives on a tmpfs charged to this limit
	c.Engine = engine
	switch engine {
	case EngineMySQL:
		c.Name = DBHostMySQL
		c.Env = map[string]string{"MYSQL_ROOT_PASSWORD": LabSecretValue, "MYSQL_USER": DBUser, "MYSQL_PASSWORD": LabSecretValue, "MYSQL_DATABASE": DBName}
		c.Port = 3306
		c.Command = []string{"mysqld", "--skip-log-bin", "--innodb-flush-log-at-trx-commit=0", "--max-connections=200", "--skip-name-resolve"}
	default:
		c.Name = DBHost
		c.Env = map[string]string{"POSTGRES_USER": DBUser, "POSTGRES_PASSWORD": LabSecretValue, "POSTGRES_DB": DBName}
		c.Port = 5432
		c.Command = []string{"postgres", "-c", "fsync=off", "-c", "full_page_writes=off", "-c", "max_connections=200"}
	}
}

// MySQLClientArgv is the fixed argv of the mysql client inside the lab database container, as the
// lab user (or root for administration), over TCP to the local server. SQL is passed on stdin,
// never as an argument (RL-FR-13).
func MySQLClientArgv(root bool, database string) []string {
	user := DBUser
	if root {
		user = "root"
	}
	argv := []string{"mysql", "--protocol=TCP", "-h127.0.0.1", "-u" + user, "-p" + LabSecretValue, "--batch", "--skip-column-names", "--default-character-set=utf8mb4"}
	if database != "" {
		argv = append(argv, database)
	}
	return argv
}

// databaseReady is the readiness probe of the lab database: the server must answer a real query
// over TCP (both official entrypoints run a socket-only temporary server during initialisation).
func databaseReady(engine string) [][]string {
	if engine == EngineMySQL {
		return [][]string{
			{"mysqladmin", "--protocol=TCP", "-h127.0.0.1", "-uroot", "-p" + LabSecretValue, "ping"},
			append(MySQLClientArgv(false, DBName), "-e", "SELECT 1"),
		}
	}
	return [][]string{
		{"pg_isready", "-q", "-h", "127.0.0.1", "-U", DBUser},
		// pg_isready can succeed during the init restart; require a real query.
		{"psql", "-h", "127.0.0.1", "-U", DBUser, "-d", DBName, "-tAc", "select 1"},
	}
}
