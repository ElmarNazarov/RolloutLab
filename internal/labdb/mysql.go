package labdb

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// ExecFunc runs a fixed argv inside the lab database container with stdin and returns its
// output. The worker drives a MySQL lab database through the official client this way: no driver,
// no published port, and SQL travels on stdin, never as an argument (RL-FR-13).
type ExecFunc func(ctx context.Context, argv []string, stdin []byte) (stdout, stderr []byte, exitCode int, err error)

// MySQLDB is a MySQL lab database driven through its own client.
type MySQLDB struct {
	run ExecFunc
	// argv builds the client argv: root (administration) or the lab user, optional database.
	argv func(root bool, database string) []string
	// oracleArgv is the client argv of the SELECT-only oracle account.
	oracleArgv []string
	database   string
}

// OracleUser is the MySQL account oracle queries run as: it holds SELECT on the lab database
// only, so a predicate can never write, whatever its text (RL-FR-20).
const OracleUser = "rl_oracle"

// NewMySQL returns a MySQL lab database handle without contacting it (see ConnectMySQL).
func NewMySQL(run ExecFunc, argv func(root bool, database string) []string, database string) *MySQLDB {
	d := &MySQLDB{run: run, argv: argv, database: database}
	for _, a := range argv(false, database) {
		if strings.HasPrefix(a, "-u") {
			a = "-u" + OracleUser
		}
		d.oracleArgv = append(d.oracleArgv, a)
	}
	return d
}

// ConnectMySQL waits (bounded) until the lab database answers and creates the SELECT-only oracle
// account. argv is lab.MySQLClientArgv; password is the ephemeral lab secret.
func ConnectMySQL(ctx context.Context, run ExecFunc, argv func(root bool, database string) []string, database, password string) (*MySQLDB, error) {
	d := NewMySQL(run, argv, database)
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, err := d.query(ctx, argv(false, database), "SELECT 1")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return nil, domain.Wrap(domain.CodeInternal, err, "lab database unreachable")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if _, err := d.query(ctx, argv(true, ""), OracleGrantSQL(database, password)); err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "create oracle account")
	}
	return d, nil
}

// OracleGrantSQL creates the SELECT-only oracle account (identifiers are fixed lab constants).
func OracleGrantSQL(database, password string) string {
	return fmt.Sprintf("CREATE USER IF NOT EXISTS '%s'@'%%' IDENTIFIED BY '%s';\nGRANT SELECT ON %s.* TO '%s'@'%%';\n",
		OracleUser, sqlQuoteLiteral(password), quoteMySQLIdent(database), OracleUser)
}

func quoteMySQLIdent(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}

func sqlQuoteLiteral(s string) string {
	return strings.NewReplacer("\\", "\\\\", "'", "''").Replace(s)
}

// Dialect of a MySQL lab database.
func (d *MySQLDB) Dialect() string { return MySQL }

// Close releases nothing: every call is a separate client process.
func (d *MySQLDB) Close() {}

// Exec runs approved SQL (possibly several statements) as the lab user.
func (d *MySQLDB) Exec(ctx context.Context, sql string) error {
	_, err := d.query(ctx, d.argv(false, d.database), sql)
	return err
}

// Script runs a script as the lab user and returns the rows its statements selected (the
// batched backfill reads its checkpoint this way).
func (d *MySQLDB) Script(ctx context.Context, sql string) ([][]any, error) {
	return d.query(ctx, d.argv(false, d.database), sql)
}

// ExecANSI runs generated SQL that quotes identifiers with double quotes (fixtures, flags).
func (d *MySQLDB) ExecANSI(ctx context.Context, sql string) error {
	return d.Exec(ctx, ansiPrelude+sql)
}

const ansiPrelude = "SET SESSION sql_mode = CONCAT(@@SESSION.sql_mode, ',ANSI_QUOTES');\n"

// ReadOnlyScript wraps one SELECT for the oracle: ANSI identifier quoting (the oracle quotes
// identifiers with double quotes), a 10 s statement limit and a READ ONLY transaction that is
// rolled back. It refuses anything but a single statement.
func ReadOnlyScript(query string) (string, error) {
	q := strings.TrimSpace(query)
	q = strings.TrimSpace(strings.TrimSuffix(q, ";"))
	if q == "" {
		return "", domain.E(domain.CodeInvalidInput, "empty oracle query")
	}
	if !SingleStatement(q) {
		return "", domain.E(domain.CodePolicyDenied, "oracle query must be a single statement")
	}
	return ansiPrelude + "SET SESSION max_execution_time = 10000;\nSTART TRANSACTION READ ONLY;\n" + q + ";\nROLLBACK;\n", nil
}

// QueryReadOnly evaluates a read-only query as the SELECT-only oracle account. MySQL queries
// carry their values inline (see HexLiteral); positional arguments are refused.
func (d *MySQLDB) QueryReadOnly(ctx context.Context, sql string, args ...any) ([][]any, error) {
	if len(args) > 0 {
		return nil, domain.E(domain.CodeInvalidInput, "mysql oracle queries take no arguments")
	}
	script, err := ReadOnlyScript(sql)
	if err != nil {
		return nil, err
	}
	rows, err := d.query(ctx, d.oracleArgv, script)
	if err != nil {
		return nil, err
	}
	if len(rows) > 100000 {
		return nil, domain.E(domain.CodeResourceLimit, "oracle query returned too many rows")
	}
	return rows, nil
}

func (d *MySQLDB) query(ctx context.Context, argv []string, sql string) ([][]any, error) {
	out, errOut, code, err := d.run(ctx, argv, []byte(sql))
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("mysql exited %d: %s", code, clientError(string(errOut)))
	}
	return ParseBatch(out), nil
}

// clientError keeps the client's error text without its password warning.
func clientError(s string) string {
	var keep []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if !strings.Contains(l, "Using a password on the command line") {
			keep = append(keep, strings.TrimSpace(l))
		}
	}
	s = strings.Join(keep, " ")
	if len(s) > 300 {
		s = s[len(s)-300:]
	}
	return s
}

// ParseBatch parses mysql --batch --skip-column-names output: tab-separated columns, one row per
// line, NULL for SQL NULL, and backslash escapes for backslash, tab, newline and NUL.
func ParseBatch(out []byte) [][]any {
	var rows [][]any
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		cols := strings.Split(line, "\t")
		row := make([]any, len(cols))
		for i, c := range cols {
			if c == "NULL" {
				row[i] = nil
				continue
			}
			row[i] = unescapeBatch(c)
		}
		rows = append(rows, row)
	}
	return rows
}

func unescapeBatch(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case '0':
				b.WriteByte(0)
			default:
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// HexLiteral renders a value as a MySQL hexadecimal literal: no quoting, no escaping, no way to
// leave the literal (RL-NFR-12).
func HexLiteral(s string) string {
	if s == "" {
		return "''"
	}
	return "X'" + hex.EncodeToString([]byte(s)) + "'"
}

// SingleStatement reports whether sql contains no statement separator outside quotes and
// comments (a trailing one is removed by the caller).
func SingleStatement(sql string) bool {
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			j := i + 1
			for j < len(sql) {
				if sql[j] == '\\' && c != '`' {
					j += 2
					continue
				}
				if sql[j] == c {
					if j+1 < len(sql) && sql[j+1] == c {
						j += 2
						continue
					}
					break
				}
				j++
			}
			if j >= len(sql) {
				return false // unterminated quote
			}
			i = j
		case c == '#' || (c == '-' && i+1 < len(sql) && sql[i+1] == '-'):
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				return false
			}
			i += end + 3
		case c == ';':
			return false
		case c == '\\' && i+1 < len(sql) && (sql[i+1] == 'G' || sql[i+1] == 'g'):
			return false // client command terminator
		}
	}
	return true
}

// DumpArgv is the fixed mysqldump argv for a logical snapshot of the lab database, derived from
// the root client argv (connection and identity options, database last).
func DumpArgv(rootClientArgv []string) []string {
	argv := []string{"mysqldump"}
	for _, a := range rootClientArgv[1 : len(rootClientArgv)-1] {
		if a == "--batch" || a == "--skip-column-names" {
			continue
		}
		argv = append(argv, a)
	}
	return append(argv, "--single-transaction", "--routines", "--triggers", "--no-tablespaces", "--hex-blob", rootClientArgv[len(rootClientArgv)-1])
}

// RestoreScript drops and recreates the lab database, then loads a dump into it (as root), so
// tables created after the snapshot do not survive the restore.
func RestoreScript(database string, dump []byte) []byte {
	q := quoteMySQLIdent(database)
	head := fmt.Sprintf("DROP DATABASE IF EXISTS %s;\nCREATE DATABASE %s;\nUSE %s;\n", q, q, q)
	return append([]byte(head), dump...)
}
