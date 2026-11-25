// Package labdb is the worker's connection to a lab database. Migrations run through Exec; oracle
// predicates run through QueryReadOnly inside a READ ONLY transaction with a statement timeout.
package labdb

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

type DB struct {
	Pool *pgxpool.Pool
}

// Connect waits (bounded) until the lab database accepts connections.
func Connect(ctx context.Context, dsn string) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "lab dsn")
	}
	cfg.MaxConns = 16
	cfg.ConnConfig.RuntimeParams["application_name"] = "rolloutlab-worker"
	deadline := time.Now().Add(60 * time.Second)
	for {
		p, err := pgxpool.NewWithConfig(ctx, cfg)
		if err == nil {
			if err = p.Ping(ctx); err == nil {
				return &DB{Pool: p}, nil
			}
			p.Close()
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
}

func (d *DB) Close() { d.Pool.Close() }

// Exec runs approved SQL (possibly several statements) with the simple protocol.
func (d *DB) Exec(ctx context.Context, sql string) error {
	c, err := d.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	_, err = c.Conn().PgConn().Exec(ctx, sql).ReadAll()
	return err
}

// ExecParams runs a single parameterised statement and returns affected rows.
func (d *DB) ExecParams(ctx context.Context, sql string, args ...any) (int64, error) {
	t, err := d.Pool.Exec(ctx, sql, args...)
	return t.RowsAffected(), err
}

// QueryReadOnly evaluates a read-only query; writes are rejected by the server.
func (d *DB) QueryReadOnly(ctx context.Context, sql string, args ...any) ([][]any, error) {
	tx, err := d.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '10s'"); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]any
	for rows.Next() {
		v, err := rows.Values()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		if len(out) > 100000 {
			return nil, domain.E(domain.CodeResourceLimit, "oracle query returned too many rows")
		}
	}
	return out, rows.Err()
}
