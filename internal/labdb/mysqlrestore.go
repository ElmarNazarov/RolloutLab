package labdb

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// Atomic MySQL restore (RL-FR-13). MySQL DDL commits implicitly, so a dump cannot be restored in
// one transaction. The restore is atomic from the lab's point of view instead: the snapshot is
// loaded into a scratch database and verified against the snapshot manifest (tables and
// CHECKSUM TABLE values), and only then does one RENAME TABLE statement, which MySQL executes
// atomically, move every current table out and every restored table in. Any failure before the
// swap leaves the lab database untouched and is an infrastructure error.

// Scratch databases of the restore procedure (fixed lab names).
const (
	RestoreScratch = "rl_restore"
	RestoreOld     = "rl_restore_old"
	RestoreVerify  = "rl_restore_verify"
)

// MySQLManifest describes a snapshot: its tables and their CHECKSUM TABLE values.
type MySQLManifest struct {
	Tables map[string]string `json:"tables"`
}

// StageScript drops and recreates a scratch database and loads a dump (made without
// --databases, so it holds no USE or CREATE DATABASE) into it.
func StageScript(scratch string, dump []byte) []byte {
	q := quoteMySQLIdent(scratch)
	head := fmt.Sprintf("DROP DATABASE IF EXISTS %s;\nCREATE DATABASE %s;\nUSE %s;\n", q, q, q)
	return append([]byte(head), dump...)
}

// inventorySQL lists the objects of a database: tables and views with their type, routines,
// triggers and events.
func inventorySQL(db string) string {
	l := "'" + sqlQuoteLiteral(db) + "'"
	return "SELECT table_name, table_type FROM information_schema.tables WHERE table_schema = " + l +
		" UNION ALL SELECT routine_name, 'ROUTINE' FROM information_schema.routines WHERE routine_schema = " + l +
		" UNION ALL SELECT trigger_name, 'TRIGGER' FROM information_schema.triggers WHERE trigger_schema = " + l +
		" UNION ALL SELECT event_name, 'EVENT' FROM information_schema.events WHERE event_schema = " + l + ";\n"
}

// ChecksumSQL is CHECKSUM TABLE over the given tables of a database.
func ChecksumSQL(db string, tables []string) string {
	parts := make([]string, len(tables))
	for i, t := range tables {
		parts[i] = quoteMySQLIdent(db) + "." + quoteMySQLIdent(t)
	}
	return "CHECKSUM TABLE " + strings.Join(parts, ", ") + ";\n"
}

// SwapSQL moves every current table of db to old and every restored table of scratch to db in a
// single RENAME TABLE statement, then drops both scratch databases. A metadata lock held by a
// session makes the rename fail after the lock wait instead of hanging.
func SwapSQL(db, scratch, old string, current, restored []string) string {
	var b strings.Builder
	qo, qs, qd := quoteMySQLIdent(old), quoteMySQLIdent(scratch), quoteMySQLIdent(db)
	fmt.Fprintf(&b, "SET SESSION lock_wait_timeout = 60;\nDROP DATABASE IF EXISTS %s;\nCREATE DATABASE %s;\n", qo, qo)
	var pairs []string
	for _, t := range current {
		pairs = append(pairs, qd+"."+quoteMySQLIdent(t)+" TO "+qo+"."+quoteMySQLIdent(t))
	}
	for _, t := range restored {
		pairs = append(pairs, qs+"."+quoteMySQLIdent(t)+" TO "+qd+"."+quoteMySQLIdent(t))
	}
	if len(pairs) > 0 {
		b.WriteString("RENAME TABLE " + strings.Join(pairs, ", ") + ";\n")
	}
	fmt.Fprintf(&b, "DROP DATABASE %s;\nDROP DATABASE IF EXISTS %s;\n", qo, qs)
	return b.String()
}

func dropScratchSQL(scratch string) string {
	return "DROP DATABASE IF EXISTS " + quoteMySQLIdent(scratch) + ";\n"
}

type restoreRun struct {
	run  ExecFunc
	argv []string
}

func (r restoreRun) script(ctx context.Context, sql []byte) ([][]any, error) {
	out, errOut, code, err := r.run(ctx, r.argv, sql)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("mysql exited %d: %s", code, clientError(string(errOut)))
	}
	return ParseBatch(out), nil
}

// tablesOf returns the base tables of a database, or UNSUPPORTED when it holds objects the table
// swap cannot move (views, routines, triggers, events).
func (r restoreRun) tablesOf(ctx context.Context, db string) ([]string, error) {
	rows, err := r.script(ctx, []byte(inventorySQL(db)))
	if err != nil {
		return nil, err
	}
	var tables []string
	for _, row := range rows {
		if len(row) != 2 {
			return nil, domain.E(domain.CodeInternal, "unexpected inventory row of %s", db)
		}
		name, typ := fmt.Sprint(row[0]), fmt.Sprint(row[1])
		if typ != "BASE TABLE" {
			return nil, domain.E(domain.CodeUnsupported, "atomic MySQL restore: %s holds %s %s; only base tables can be swapped atomically", db, strings.ToLower(typ), name)
		}
		tables = append(tables, name)
	}
	sort.Strings(tables)
	return tables, nil
}

func (r restoreRun) checksums(ctx context.Context, db string, tables []string) (map[string]string, error) {
	out := map[string]string{}
	if len(tables) == 0 {
		return out, nil
	}
	rows, err := r.script(ctx, []byte(ChecksumSQL(db, tables)))
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if len(row) != 2 || row[1] == nil {
			return nil, domain.E(domain.CodeInternal, "no checksum for a table of %s", db)
		}
		out[strings.TrimPrefix(fmt.Sprint(row[0]), db+".")] = fmt.Sprint(row[1])
	}
	return out, nil
}

// stage loads the dump into scratch and returns its verified tables and checksums.
func (r restoreRun) stage(ctx context.Context, scratch string, dump []byte) ([]string, map[string]string, error) {
	if _, err := r.script(ctx, StageScript(scratch, dump)); err != nil {
		return nil, nil, domain.Wrap(domain.CodeInternal, err, "load snapshot into %s", scratch)
	}
	tables, err := r.tablesOf(ctx, scratch)
	if err != nil {
		return nil, nil, err
	}
	sums, err := r.checksums(ctx, scratch, tables)
	return tables, sums, err
}

func cleanupCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
}

// MySQLManifestOf loads a dump into a verification scratch database and records its tables and
// checksums: a manifest consistent with the dump by construction, and proof it loads.
// rootArgv is lab.MySQLClientArgv (the root client is used).
func MySQLManifestOf(ctx context.Context, run ExecFunc, rootArgv func(bool, string) []string, dump []byte) (MySQLManifest, error) {
	r := restoreRun{run: run, argv: rootArgv(true, "")}
	defer func() {
		c, cancel := cleanupCtx(ctx)
		defer cancel()
		_, _ = r.script(c, []byte(dropScratchSQL(RestoreVerify)))
	}()
	_, sums, err := r.stage(ctx, RestoreVerify, dump)
	if err != nil {
		return MySQLManifest{}, err
	}
	return MySQLManifest{Tables: sums}, nil
}

// RestoreMySQL restores a dump into db atomically (see the package comment above): stage and
// verify against want, close the lab user's other sessions, swap in one RENAME TABLE statement.
func RestoreMySQL(ctx context.Context, run ExecFunc, rootArgv func(bool, string) []string, db string, dump []byte, want MySQLManifest) error {
	if want.Tables == nil {
		return domain.E(domain.CodeInternal, "atomic MySQL restore: no snapshot manifest")
	}
	r := restoreRun{run: run, argv: rootArgv(true, "")}
	swapped := false
	defer func() {
		if !swapped {
			c, cancel := cleanupCtx(ctx)
			defer cancel()
			_, _ = r.script(c, []byte(dropScratchSQL(RestoreScratch)))
		}
	}()
	restored, sums, err := r.stage(ctx, RestoreScratch, dump)
	if err != nil {
		return err
	}
	if len(sums) != len(want.Tables) {
		return domain.E(domain.CodeInternal, "atomic MySQL restore: %d tables restored, snapshot has %d", len(sums), len(want.Tables))
	}
	for t, v := range want.Tables {
		if sums[t] != v {
			return domain.E(domain.CodeInternal, "atomic MySQL restore: table %s does not match the snapshot (checksum %q, want %q)", t, sums[t], v)
		}
	}
	current, err := r.tablesOf(ctx, db)
	if err != nil {
		return err
	}
	// The lab user's sessions (services, the worker's own client calls are separate processes)
	// could hold metadata locks on the tables; ids are server integers.
	procs, err := r.script(ctx, []byte("SELECT id FROM information_schema.processlist WHERE db = '"+sqlQuoteLiteral(db)+"' AND id <> CONNECTION_ID();\n"))
	if err != nil {
		return domain.Wrap(domain.CodeInternal, err, "list sessions of %s", db)
	}
	for _, p := range procs {
		if len(p) == 1 {
			if id, err := strconv.ParseUint(fmt.Sprint(p[0]), 10, 64); err == nil {
				// A session that ended meanwhile makes KILL fail; that is not a restore failure.
				_, _ = r.script(ctx, []byte(fmt.Sprintf("KILL CONNECTION %d;\n", id)))
			}
		}
	}
	if _, err := r.script(ctx, []byte(SwapSQL(db, RestoreScratch, RestoreOld, current, restored))); err != nil {
		return domain.Wrap(domain.CodeInternal, err, "swap restored tables into %s", db)
	}
	swapped = true
	return nil
}
