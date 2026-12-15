package storage

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

//go:embed migrations/*.sql
var migrations embed.FS

// PGStore is the team-mode PostgreSQL metadata store. Queries are fixed, parameterized SQL;
// table names come only from the Kind allowlist.
type PGStore struct {
	pool *pgxpool.Pool
}

var validKind = func() map[Kind]bool {
	m := map[Kind]bool{}
	for _, k := range AllKinds {
		m[k] = true
	}
	return m
}()

func table(k Kind) (string, error) {
	if !validKind[k] {
		return "", domain.E(domain.CodeInvalidInput, "unknown kind %q", k)
	}
	return string(k), nil
}

// Migrate applies embedded goose migrations.
func Migrate(ctx context.Context, dsn string) error {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return err
	}
	db := stdlib.OpenDB(*cfg)
	defer db.Close()
	return migrateDB(ctx, db)
}

func migrateDB(ctx context.Context, db *sql.DB) error {
	goose.SetBaseFS(migrations)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.UpContext(ctx, db, "migrations")
}

// NewPGStore connects and migrates.
func NewPGStore(ctx context.Context, dsn string) (*PGStore, error) {
	if err := Migrate(ctx, dsn); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return &PGStore{pool: pool}, nil
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func isFK(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23503"
}

const cols = "id, project_id, status, key, hash, parent, version, created_at, updated_at, expires_at, doc"

func scan(row pgx.Row, k Kind) (Record, error) {
	var r Record
	var doc []byte
	err := row.Scan(&r.ID, &r.Project, &r.Status, &r.Key, &r.Hash, &r.Parent, &r.Version, &r.CreatedAt, &r.UpdatedAt, &r.ExpiresAt, &doc)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, domain.ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	r.Kind = k
	r.Doc = json.RawMessage(doc)
	return r, nil
}

func (s *PGStore) Put(ctx context.Context, r Record) error {
	t, err := table(r.Kind)
	if err != nil {
		return err
	}
	if r.Version == 0 {
		r.Version = 1
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = domain.Now()
	}
	_, err = s.pool.Exec(ctx, "INSERT INTO "+t+" ("+cols+") VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8,$9,$10)",
		r.ID, r.Project, r.Status, r.Key, r.Hash, r.Parent, r.Version, r.CreatedAt, r.ExpiresAt, []byte(r.Doc))
	if isUnique(err) {
		return ErrConflict
	}
	if isFK(err) {
		return domain.E(domain.CodeInvalidInput, "project %s does not exist", r.Project)
	}
	return err
}

func (s *PGStore) Update(ctx context.Context, r Record, expect int64) (Record, error) {
	t, err := table(r.Kind)
	if err != nil {
		return Record{}, err
	}
	row := s.pool.QueryRow(ctx, "UPDATE "+t+" SET status=$3, key=$4, hash=$5, parent=$6, version=version+1, updated_at=now(), expires_at=$7, doc=$8 WHERE id=$1 AND project_id=$2 AND version=$9 RETURNING "+cols,
		r.ID, r.Project, r.Status, r.Key, r.Hash, r.Parent, r.ExpiresAt, []byte(r.Doc), expect)
	out, err := scan(row, r.Kind)
	if isUnique(err) {
		return Record{}, ErrConflict
	}
	if IsNotFound(err) {
		if _, gerr := s.Get(ctx, r.Kind, r.Project, r.ID); gerr == nil {
			return Record{}, ErrConflict
		}
		return Record{}, domain.ErrNotFound
	}
	return out, err
}

func (s *PGStore) Get(ctx context.Context, k Kind, project, id string) (Record, error) {
	t, err := table(k)
	if err != nil {
		return Record{}, err
	}
	return scan(s.pool.QueryRow(ctx, "SELECT "+cols+" FROM "+t+" WHERE id=$1 AND project_id=$2", id, project), k)
}

func (s *PGStore) GetByKey(ctx context.Context, k Kind, project, key string) (Record, error) {
	t, err := table(k)
	if err != nil {
		return Record{}, err
	}
	if key == "" {
		return Record{}, domain.ErrNotFound
	}
	return scan(s.pool.QueryRow(ctx, "SELECT "+cols+" FROM "+t+" WHERE project_id=$1 AND key=$2", project, key), k)
}

func (s *PGStore) GetGlobalByHash(ctx context.Context, k Kind, hash string) (Record, error) {
	t, err := table(k)
	if err != nil {
		return Record{}, err
	}
	if hash == "" {
		return Record{}, domain.ErrNotFound
	}
	return scan(s.pool.QueryRow(ctx, "SELECT "+cols+" FROM "+t+" WHERE hash=$1 LIMIT 1", hash), k)
}

func (s *PGStore) List(ctx context.Context, k Kind, project string, q ListQuery) ([]Record, string, error) {
	t, err := table(k)
	if err != nil {
		return nil, "", err
	}
	ts, cid, err := decodeCursor(q.Cursor)
	if err != nil {
		return nil, "", err
	}
	limit := clampLimit(q.Limit)
	var after *time.Time
	if q.Cursor != "" {
		x := time.Unix(0, ts).UTC()
		after = &x
	}
	rows, err := s.pool.Query(ctx, "SELECT "+cols+" FROM "+t+` WHERE project_id=$1
		AND ($2 = '' OR status=$2) AND ($3 = '' OR parent=$3) AND ($4 = '' OR hash=$4)
		AND ($5::timestamptz IS NULL OR (created_at, id) > ($5, $6))
		ORDER BY created_at, id LIMIT $7`, project, q.Status, q.Parent, q.Hash, after, cid, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := scan(rows, k)
		if err != nil {
			return nil, "", err
		}
		out = append(out, r)
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = EncodeCursor(out[limit-1])
	}
	return out, next, rows.Err()
}

func (s *PGStore) Delete(ctx context.Context, k Kind, project, id string) error {
	t, err := table(k)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, "DELETE FROM "+t+" WHERE id=$1 AND project_id=$2", id, project)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

func (s *PGStore) AppendEvent(ctx context.Context, project, campaign, typ string, data any) (int64, error) {
	b, err := json.Marshal(data)
	if err != nil {
		return 0, err
	}
	var seq int64
	// Serialize per campaign via the campaign row lock; seq is gapless and ordered.
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT 1 FROM campaigns WHERE id=$1 AND project_id=$2 FOR UPDATE", campaign, project); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT COALESCE(MAX(seq),0)+1 FROM campaign_events WHERE campaign_id=$1", campaign).Scan(&seq); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO campaign_events (campaign_id, project_id, seq, type, data) VALUES ($1,$2,$3,$4,$5)", campaign, project, seq, typ, b)
		return err
	})
	return seq, err
}

// Commit applies the batch in one transaction (RL-NFR-09). The campaign rows of the events are
// locked so event sequence numbers stay gapless and ordered.
func (s *PGStore) Commit(ctx context.Context, b Batch) (Record, error) {
	var out Record
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if b.Update != nil {
			r := *b.Update
			t, err := table(r.Kind)
			if err != nil {
				return err
			}
			row := tx.QueryRow(ctx, "UPDATE "+t+" SET status=$3, key=$4, hash=$5, parent=$6, version=version+1, updated_at=now(), expires_at=$7, doc=$8 WHERE id=$1 AND project_id=$2 AND version=$9 RETURNING "+cols,
				r.ID, r.Project, r.Status, r.Key, r.Hash, r.Parent, r.ExpiresAt, []byte(r.Doc), b.ExpectVersion)
			o, err := scan(row, r.Kind)
			if isUnique(err) {
				return ErrConflict
			}
			if IsNotFound(err) {
				var one int
				if qerr := tx.QueryRow(ctx, "SELECT 1 FROM "+t+" WHERE id=$1 AND project_id=$2", r.ID, r.Project).Scan(&one); qerr == nil {
					return ErrConflict
				}
				return domain.ErrNotFound
			}
			if err != nil {
				return err
			}
			out = o
		}
		for _, r := range b.Puts {
			t, err := table(r.Kind)
			if err != nil {
				return err
			}
			if r.Version == 0 {
				r.Version = 1
			}
			if r.CreatedAt.IsZero() {
				r.CreatedAt = domain.Now()
			}
			_, err = tx.Exec(ctx, "INSERT INTO "+t+" ("+cols+") VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8,$9,$10)",
				r.ID, r.Project, r.Status, r.Key, r.Hash, r.Parent, r.Version, r.CreatedAt, r.ExpiresAt, []byte(r.Doc))
			if isUnique(err) {
				return ErrConflict
			}
			if isFK(err) {
				return domain.E(domain.CodeInvalidInput, "project %s does not exist", r.Project)
			}
			if err != nil {
				return err
			}
		}
		for _, ev := range b.Events {
			d, err := json.Marshal(ev.Data)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "SELECT 1 FROM campaigns WHERE id=$1 AND project_id=$2 FOR UPDATE", ev.Campaign, ev.Project); err != nil {
				return err
			}
			var seq int64
			if err := tx.QueryRow(ctx, "SELECT COALESCE(MAX(seq),0)+1 FROM campaign_events WHERE campaign_id=$1", ev.Campaign).Scan(&seq); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "INSERT INTO campaign_events (campaign_id, project_id, seq, type, data) VALUES ($1,$2,$3,$4,$5)", ev.Campaign, ev.Project, seq, ev.Type, d); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	return out, nil
}

func (s *PGStore) RedactEvents(ctx context.Context, project, campaign string) (int, error) {
	tag, err := s.pool.Exec(ctx, "UPDATE campaign_events SET data=$3::jsonb WHERE project_id=$1 AND campaign_id=$2 AND data<>$3::jsonb", project, campaign, string(RedactedEvent))
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func (s *PGStore) Events(ctx context.Context, project, campaign string, after int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rows, err := s.pool.Query(ctx, "SELECT campaign_id, project_id, seq, type, data, at FROM campaign_events WHERE project_id=$1 AND campaign_id=$2 AND seq>$3 ORDER BY seq LIMIT $4", project, campaign, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var d []byte
		if err := rows.Scan(&e.Campaign, &e.Project, &e.Seq, &e.Type, &d, &e.At); err != nil {
			return nil, err
		}
		e.Data = d
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PGStore) ListAllProjects(ctx context.Context) ([]Record, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+cols+" FROM projects WHERE id <> '_global' ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := scan(rows, KindProject)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Ping checks connectivity (doctor/readiness).
func (s *PGStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *PGStore) Close() error { s.pool.Close(); return nil }
