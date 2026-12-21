package backfill

import (
	"context"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/fixtures"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// MySQL backfill (RL-FR-13, RL-FR-14). The MySQL lab database is driven through its own client
// (labdb.MySQLDB), one script per call, so every batch is one script holding one transaction: lock
// the next keys in key order, fill the NULL targets from the rows' old values, and move the
// checkpoint to the batch's largest key. The semantics are those of Run on PostgreSQL: resumable
// from the checkpoint, idempotent (only rows that still need the backfill are touched), and a
// completed run starts over to pick up rows written since.

// MySQLScripter runs a SQL script as the lab user and returns the rows it selected.
type MySQLScripter interface {
	Script(ctx context.Context, sql string) ([][]any, error)
}

// mysqlANSI makes the generated double-quoted identifiers valid MySQL (ANSI_QUOTES).
const mysqlANSI = "SET SESSION sql_mode = CONCAT(@@SESSION.sql_mode, ',ANSI_QUOTES');\n"

const mysqlCheckpointDDL = `CREATE TABLE IF NOT EXISTS "_rolloutlab_backfill" (
  run_id varchar(255) PRIMARY KEY, last_key text, batches int NOT NULL DEFAULT 0, "rows" bigint NOT NULL DEFAULT 0, done boolean NOT NULL DEFAULT false)`

// mysqlKey converts a key between its column type and the checkpoint's text form exactly.
type mysqlKey struct {
	toText   func(expr string) string
	fromText func(expr string) string
}

var reMySQLCharset = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// mysqlKeyCodec maps a key column type (information_schema DATA_TYPE, COLUMN_TYPE, character set
// and collation) to its exact text conversion. Approximate key types are UNSUPPORTED.
func mysqlKeyCodec(dataType, columnType, charset, collation string) (mysqlKey, error) {
	cast := func(e string) string { return "CAST(" + e + " AS CHAR)" }
	to := func(typ string) func(string) string {
		return func(e string) string { return "CAST(" + e + " AS " + typ + ")" }
	}
	switch strings.ToLower(dataType) {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint":
		if strings.Contains(strings.ToLower(columnType), "unsigned") {
			return mysqlKey{cast, to("UNSIGNED")}, nil
		}
		return mysqlKey{cast, to("SIGNED")}, nil
	case "decimal", "numeric":
		return mysqlKey{cast, to("DECIMAL(65,30)")}, nil
	case "date":
		return mysqlKey{cast, to("DATE")}, nil
	case "datetime", "timestamp":
		return mysqlKey{cast, to("DATETIME(6)")}, nil
	case "char", "varchar":
		if !reMySQLCharset.MatchString(charset) || !reMySQLCharset.MatchString(collation) {
			return mysqlKey{}, domain.E(domain.CodeInvalidInput, "backfill key character set %q / collation %q", charset, collation)
		}
		return mysqlKey{func(e string) string { return e }, func(e string) string {
			return "(CONVERT(" + e + " USING " + charset + ") COLLATE " + collation + ")"
		}}, nil
	case "binary", "varbinary":
		return mysqlKey{func(e string) string { return "HEX(" + e + ")" }, func(e string) string { return "UNHEX(" + e + ")" }}, nil
	}
	return mysqlKey{}, domain.E(domain.CodeUnsupported, "backfill key type %s is not supported on MySQL (integer, decimal, date, datetime, character or binary keys)", columnType)
}

func mysqlText(s string) string { return "CONVERT(" + labdb.HexLiteral(s) + " USING utf8mb4)" }

// MySQLStatements renders the batch script (without the session prelude and @rl_last) and the
// "still needed" count (exposed for review).
func MySQLStatements(d releases.BackfillDecl, k mysqlKey, runID string) (batch, needed string) {
	q := fixtures.QuoteIdent
	size := d.BatchSize
	if size <= 0 {
		size = 1000
	}
	cols := sortedKeys(d.Set)
	var nullsS, nullsT, srcs, sets []string
	for i, col := range cols {
		nullsS = append(nullsS, fmt.Sprintf("s.%s IS NULL", q(col)))
		nullsT = append(nullsT, fmt.Sprintf("t.%s IS NULL", q(col)))
		srcs = append(srcs, fmt.Sprintf("s.%s AS rl_s%d", q(d.Set[col]), i))
		src := fmt.Sprintf("b.rl_s%d", i)
		if fb, ok := d.NullFallback[col]; ok {
			src = fmt.Sprintf("COALESCE(%s, %s)", src, mysqlText(fb))
		}
		// Only fill a NULL target (see Statements): a value already written is never overwritten.
		sets = append(sets, fmt.Sprintf("t.%[1]s = COALESCE(t.%[1]s, %[2]s)", q(col), src))
	}
	key, tbl := q(d.Key), q(d.Table)
	where := fmt.Sprintf("WHERE (@rl_last IS NULL OR s.%s > %s) AND (%s) ORDER BY s.%s LIMIT %d", key, k.fromText("@rl_last"), strings.Join(nullsS, " OR "), key, size)
	run := mysqlText(runID)
	batch = fmt.Sprintf(`START TRANSACTION;
SELECT COUNT(*), MAX(rl_k) INTO @rl_n, @rl_max FROM (SELECT s.%[1]s AS rl_k FROM %[2]s s %[3]s FOR UPDATE) b;
UPDATE %[2]s t JOIN (SELECT s.%[1]s AS rl_k, %[4]s FROM %[2]s s %[3]s) b ON t.%[1]s = b.rl_k SET %[5]s;
UPDATE "_rolloutlab_backfill" SET last_key = IF(@rl_n > 0, %[6]s, last_key), batches = batches + IF(@rl_n > 0, 1, 0), "rows" = "rows" + @rl_n, done = (@rl_n = 0) WHERE run_id = %[7]s;
COMMIT;
SELECT @rl_n, IFNULL(HEX(%[6]s), '');
`, key, tbl, where, strings.Join(srcs, ", "), strings.Join(sets, ", "), k.toText("@rl_max"), run)
	needed = fmt.Sprintf("SELECT COUNT(*) FROM %s t WHERE (%s)", tbl, strings.Join(nullsT, " OR "))
	return batch, needed
}

func cell(rows [][]any, i int) string {
	if len(rows) != 1 || len(rows[0]) <= i || rows[0][i] == nil {
		return ""
	}
	return fmt.Sprint(rows[0][i])
}

func unhex(s string) (string, error) {
	b, err := hex.DecodeString(s)
	return string(b), err
}

// RunMySQL executes (or resumes) the backfill on a MySQL lab database.
func RunMySQL(ctx context.Context, db MySQLScripter, d releases.BackfillDecl, opt Options) (*Report, error) {
	if err := Validate(d); err != nil {
		return nil, err
	}
	if opt.RunID == "" {
		opt.RunID = "backfill:" + d.Table
	}
	script := func(sql string) ([][]any, error) { return db.Script(ctx, mysqlANSI+sql) }
	if _, err := script(mysqlCheckpointDDL + ";\n"); err != nil {
		return nil, err
	}
	// Table and key are validated plain identifiers, safe as literals.
	kt, err := script(fmt.Sprintf("SELECT DATA_TYPE, COLUMN_TYPE, CHARACTER_SET_NAME, COLLATION_NAME FROM information_schema.columns "+
		"WHERE table_schema = DATABASE() AND table_name = '%s' AND column_name = '%s';\n", d.Table, d.Key))
	if err != nil {
		return nil, err
	}
	if len(kt) != 1 || len(kt[0]) != 4 {
		return nil, domain.E(domain.CodeInvalidInput, "backfill key %s.%s not found", d.Table, d.Key)
	}
	k, err := mysqlKeyCodec(cell(kt, 0), cell(kt, 1), cell(kt, 2), cell(kt, 3))
	if err != nil {
		return nil, err
	}
	batchSQL, neededSQL := MySQLStatements(d, k, opt.RunID)
	rep := &Report{RunID: opt.RunID}
	var last *string
	cp, err := script("SELECT last_key IS NULL, IFNULL(HEX(last_key), ''), batches, \"rows\", done FROM \"_rolloutlab_backfill\" WHERE run_id = " + mysqlText(opt.RunID) + ";\n")
	if err != nil {
		return nil, err
	}
	if len(cp) == 0 {
		if _, err := script("INSERT INTO \"_rolloutlab_backfill\" (run_id) VALUES (" + mysqlText(opt.RunID) + ");\n"); err != nil {
			return nil, err
		}
	} else {
		rep.Resumed = true
		if rep.Batches, err = strconv.Atoi(cell(cp, 2)); err != nil {
			return nil, domain.Wrap(domain.CodeInternal, err, "backfill checkpoint")
		}
		if rep.Rows, err = strconv.ParseInt(cell(cp, 3), 10, 64); err != nil {
			return nil, domain.Wrap(domain.CodeInternal, err, "backfill checkpoint")
		}
		if cell(cp, 0) == "0" && cell(cp, 4) != "1" {
			s, err := unhex(cell(cp, 1))
			if err != nil {
				return nil, domain.Wrap(domain.CodeInternal, err, "backfill checkpoint key")
			}
			last = &s
		}
		// done: re-run after completion starts over to pick up rows written since (idempotent).
	}
	thisRun := 0
	for {
		start := "SET @rl_last = NULL;\n"
		if last != nil {
			start = "SET @rl_last = " + mysqlText(*last) + ";\n"
		}
		res, err := script(start + batchSQL)
		if err != nil {
			return rep, domain.Wrap(domain.CodeInvalidInput, err, "backfill batch")
		}
		n, err := strconv.ParseInt(cell(res, 0), 10, 64)
		if err != nil {
			return rep, domain.Wrap(domain.CodeInternal, err, "backfill batch result")
		}
		if n == 0 {
			rep.Done = true
			break
		}
		maxKey, err := unhex(cell(res, 1))
		if err != nil {
			return rep, domain.Wrap(domain.CodeInternal, err, "backfill batch key")
		}
		last = &maxKey
		rep.Batches++
		rep.Rows += n
		thisRun++
		if opt.FailAfterBatches > 0 && thisRun >= opt.FailAfterBatches {
			rep.Interrupted = true
			break
		}
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
	}
	if last != nil {
		rep.LastKey = *last
	}
	rem, err := script(neededSQL + ";\n")
	if err != nil {
		return rep, err
	}
	if rep.Remaining, err = strconv.ParseInt(cell(rem, 0), 10, 64); err != nil {
		return rep, domain.Wrap(domain.CodeInternal, err, "backfill remaining")
	}
	if rep.Interrupted {
		return rep, ErrInjected
	}
	return rep, nil
}
