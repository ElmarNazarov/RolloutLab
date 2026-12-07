// Package backfill executes approved, typed backfill recipes in key-ordered batches with durable
// checkpoints (RL-FR-14). A run can be interrupted (fault injection) and resumed; re-runs only touch
// rows that still need the backfill, so the recipe is idempotent.
package backfill

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/fixtures"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

var ident = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ErrInjected marks a deliberate interruption.
var ErrInjected = errors.New("backfill interrupted by fault injection")

type Options struct {
	RunID            string
	FailAfterBatches int // 0 = no fault
}

type Report struct {
	RunID       string `json:"runId"`
	Batches     int    `json:"batches"`
	Rows        int64  `json:"rows"`
	LastKey     string `json:"lastKey,omitempty"`
	Resumed     bool   `json:"resumed"`
	Interrupted bool   `json:"interrupted"`
	Done        bool   `json:"done"`
	Remaining   int64  `json:"remaining"`
}

// Validate checks the typed recipe.
func Validate(d releases.BackfillDecl) error {
	if !ident.MatchString(d.Table) || !ident.MatchString(d.Key) {
		return domain.E(domain.CodeInvalidInput, "backfill table/key must be plain identifiers")
	}
	if len(d.Set) == 0 {
		return domain.E(domain.CodeInvalidInput, "backfill needs at least one set column")
	}
	for k, v := range d.Set {
		if !ident.MatchString(k) || !ident.MatchString(v) {
			return domain.E(domain.CodeInvalidInput, "backfill set %s=%s must map column to column", k, v)
		}
	}
	for k := range d.NullFallback {
		if _, ok := d.Set[k]; !ok {
			return domain.E(domain.CodeInvalidInput, "nullFallback for %s without a set entry", k)
		}
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// Statements renders the batch statement and the "still needed" predicate (exposed for review).
func Statements(d releases.BackfillDecl, keyType string) (batch, needed string) {
	q := fixtures.QuoteIdent
	var sets, nulls []string
	for _, col := range sortedKeys(d.Set) {
		src := q(d.Set[col])
		if fb, ok := d.NullFallback[col]; ok {
			src = fmt.Sprintf("COALESCE(%s, %s)", src, fixtures.QuoteLiteral(fb))
		}
		// Only fill a NULL target: another column of the same row still being NULL must not
		// overwrite a value that was already written (e.g. by an acknowledged write of the new version).
		sets = append(sets, fmt.Sprintf("%s = COALESCE(t.%s, %s)", q(col), q(col), src))
		nulls = append(nulls, fmt.Sprintf("t.%s IS NULL", q(col)))
	}
	need := "(" + strings.Join(nulls, " OR ") + ")"
	batch = fmt.Sprintf(`WITH b AS (SELECT t.%[2]s FROM %[1]s t WHERE ($1::text IS NULL OR t.%[2]s > CAST($1 AS %[5]s)) AND %[4]s ORDER BY t.%[2]s LIMIT $2 FOR UPDATE)
UPDATE %[1]s t SET %[3]s FROM b WHERE t.%[2]s = b.%[2]s RETURNING t.%[2]s::text`,
		q(d.Table), q(d.Key), strings.Join(sets, ", "), need, keyType)
	needed = fmt.Sprintf("SELECT count(*) FROM %s t WHERE %s", q(d.Table), need)
	return batch, needed
}

const checkpointDDL = `CREATE TABLE IF NOT EXISTS _rolloutlab_backfill (
  run_id text PRIMARY KEY, last_key text, batches int NOT NULL DEFAULT 0, rows bigint NOT NULL DEFAULT 0, done boolean NOT NULL DEFAULT false)`

// Run executes (or resumes) the backfill.
func Run(ctx context.Context, pool *pgxpool.Pool, d releases.BackfillDecl, opt Options) (*Report, error) {
	if err := Validate(d); err != nil {
		return nil, err
	}
	if opt.RunID == "" {
		opt.RunID = "backfill:" + d.Table
	}
	size := d.BatchSize
	if size <= 0 {
		size = 1000
	}
	if _, err := pool.Exec(ctx, checkpointDDL); err != nil {
		return nil, err
	}
	var keyType string
	if err := pool.QueryRow(ctx, `SELECT format_type(a.atttypid, a.atttypmod) FROM pg_attribute a
		WHERE a.attrelid = to_regclass($1) AND a.attname = $2 AND NOT a.attisdropped`, d.Table, d.Key).Scan(&keyType); err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "backfill key %s.%s", d.Table, d.Key)
	}
	batchSQL, neededSQL := Statements(d, keyType)
	rep := &Report{RunID: opt.RunID}
	var last *string
	var done bool
	err := pool.QueryRow(ctx, `SELECT last_key, batches, rows, done FROM _rolloutlab_backfill WHERE run_id = $1`, opt.RunID).
		Scan(&last, &rep.Batches, &rep.Rows, &done)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := pool.Exec(ctx, `INSERT INTO _rolloutlab_backfill (run_id) VALUES ($1)`, opt.RunID); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		rep.Resumed = true
		if done {
			// Re-run after completion: start over to pick up rows written since (idempotent).
			last = nil
		}
	}
	thisRun := 0
	for {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return rep, err
		}
		rows, err := tx.Query(ctx, batchSQL, last, size)
		if err != nil {
			_ = tx.Rollback(ctx)
			return rep, domain.Wrap(domain.CodeInvalidInput, err, "backfill batch")
		}
		var maxKey string
		var keys []string
		n := int64(0)
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				_ = tx.Rollback(ctx)
				return rep, err
			}
			n++
			keys = append(keys, k)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			_ = tx.Rollback(ctx)
			return rep, err
		}
		if n == 0 {
			if _, err := tx.Exec(ctx, `UPDATE _rolloutlab_backfill SET done = true WHERE run_id = $1`, opt.RunID); err != nil {
				_ = tx.Rollback(ctx)
				return rep, err
			}
			if err := tx.Commit(ctx); err != nil {
				return rep, err
			}
			rep.Done = true
			break
		}
		// RETURNING order is not guaranteed; checkpoint the true maximum key of this batch.
		if err := tx.QueryRow(ctx, fmt.Sprintf("SELECT max(%s)::text FROM %s WHERE %s::text = ANY($1)",
			fixtures.QuoteIdent(d.Key), fixtures.QuoteIdent(d.Table), fixtures.QuoteIdent(d.Key)), keys).Scan(&maxKey); err != nil {
			_ = tx.Rollback(ctx)
			return rep, err
		}
		if _, err := tx.Exec(ctx, `UPDATE _rolloutlab_backfill SET last_key = $2, batches = batches + 1, rows = rows + $3 WHERE run_id = $1`, opt.RunID, maxKey, n); err != nil {
			_ = tx.Rollback(ctx)
			return rep, err
		}
		if err := tx.Commit(ctx); err != nil {
			return rep, err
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
	if err := pool.QueryRow(ctx, neededSQL).Scan(&rep.Remaining); err != nil {
		return rep, err
	}
	if rep.Interrupted {
		return rep, ErrInjected
	}
	return rep, nil
}
