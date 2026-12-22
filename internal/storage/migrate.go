package storage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// Metadata schema migrations are digest-pinned (Master §13 "signed migrations"; RL-NFR-20):
// migrations/SHA256SUMS lists every embedded migration with its SHA-256 and is part of the signed
// release binary. At start-up the embedded files must match the manifest exactly, every migration
// the database has applied must be known to this build, and the digest recorded when it was
// applied must equal the manifest's. Anything else refuses to start with CONFLICT. Released
// migrations are never edited; a schema change is a new migration (docs/operations/upgrade.md).

// MigrationsDir is the embedded migrations directory.
const migrationsDir = "migrations"

// digestTable records the SHA-256 of each applied migration next to goose's version table.
const digestTable = "rolloutlab_schema_migrations"

var migrationNameRe = regexp.MustCompile(`^([0-9]{5})_[a-z0-9_]+\.sql$`)

// Migration is one manifest entry.
type Migration struct {
	Version int64  `json:"version"`
	Name    string `json:"name"`
	SHA256  string `json:"sha256"`
}

// loadManifest parses migrations/SHA256SUMS and checks it against the embedded .sql files.
func loadManifest(fsys fs.FS) (map[int64]Migration, error) {
	sums, err := fs.ReadFile(fsys, path.Join(migrationsDir, "SHA256SUMS"))
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "migration manifest missing")
	}
	out := map[int64]Migration{}
	byName := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for line := 1; sc.Scan(); line++ {
		text := sc.Text()
		if text == "" {
			continue
		}
		// sha256sum format: "<64 hex>  <name>" or "<64 hex> *<name>".
		if len(text) < 67 || text[64] != ' ' || (text[65] != ' ' && text[65] != '*') {
			return nil, domain.E(domain.CodeInternal, "migration manifest line %d is malformed", line)
		}
		sum, name := text[:64], text[66:]
		if _, err := hex.DecodeString(sum); err != nil || len(sum) != 64 {
			return nil, domain.E(domain.CodeInternal, "migration manifest line %d: bad digest", line)
		}
		m := migrationNameRe.FindStringSubmatch(name)
		if m == nil {
			return nil, domain.E(domain.CodeInternal, "migration manifest line %d: bad file name %q", line, name)
		}
		v, _ := strconv.ParseInt(m[1], 10, 64)
		if _, dup := out[v]; dup || byName[name] {
			return nil, domain.E(domain.CodeInternal, "migration manifest lists version %d twice", v)
		}
		out[v] = Migration{Version: v, Name: name, SHA256: sum}
		byName[name] = true
	}
	files, err := fs.Glob(fsys, path.Join(migrationsDir, "*.sql"))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, f := range files {
		name := path.Base(f)
		seen[name] = true
		if !byName[name] {
			return nil, domain.E(domain.CodeConflict, "migration %s is not in the manifest", name)
		}
		b, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		m := migrationNameRe.FindStringSubmatch(name)
		v, _ := strconv.ParseInt(m[1], 10, 64)
		if got := hex.EncodeToString(sum[:]); got != out[v].SHA256 {
			return nil, domain.E(domain.CodeConflict, "migration %s has sha256 %s, the manifest pins %s", name, got, out[v].SHA256)
		}
	}
	for name := range byName {
		if !seen[name] {
			return nil, domain.E(domain.CodeConflict, "migration %s is in the manifest but not embedded", name)
		}
	}
	return out, nil
}

func latest(manifest map[int64]Migration) int64 {
	var max int64
	for v := range manifest {
		if v > max {
			max = v
		}
	}
	return max
}

// checkApplied compares the database's applied versions and recorded digests with the manifest.
// It returns the applied versions without a recorded digest (installs from before digests were
// recorded adopt the manifest's digest on first start).
func checkApplied(applied []int64, recorded map[int64]string, manifest map[int64]Migration) ([]int64, error) {
	var adopt []int64
	for _, v := range applied {
		m, ok := manifest[v]
		if !ok {
			return nil, domain.E(domain.CodeConflict,
				"metadata schema version %d is newer than this RolloutLab build (it knows up to %d); run the release that applied it, or roll back by restoring the pre-upgrade backup (docs/operations/upgrade.md)", v, latest(manifest))
		}
		rec, has := recorded[v]
		switch {
		case !has:
			adopt = append(adopt, v)
		case rec != m.SHA256:
			return nil, domain.E(domain.CodeConflict,
				"migration %s was applied with sha256 %s but this build pins %s; refusing a modified migration", m.Name, rec, m.SHA256)
		}
	}
	return adopt, nil
}

func openDSN(dsn string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	return stdlib.OpenDB(*cfg), nil
}

func gooseInit() error {
	goose.SetBaseFS(migrations)
	goose.SetLogger(goose.NopLogger())
	return goose.SetDialect("postgres")
}

// appliedVersions folds goose's version table (one row per apply or rollback) into the set of
// currently applied versions.
func appliedVersions(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]int64, error) {
	var exists bool
	if err := q.QueryRowContext(ctx, "SELECT to_regclass('goose_db_version') IS NOT NULL").Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, "SELECT version_id, is_applied FROM goose_db_version ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	state := map[int64]bool{}
	for rows.Next() {
		var v int64
		var ok bool
		if err := rows.Scan(&v, &ok); err != nil {
			return nil, err
		}
		state[v] = ok
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []int64
	for v, ok := range state {
		if ok && v > 0 {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func recordedDigests(ctx context.Context, c *sql.Conn) (map[int64]string, error) {
	rows, err := c.QueryContext(ctx, "SELECT version, sha256 FROM "+digestTable)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var v int64
		var s string
		if err := rows.Scan(&v, &s); err != nil {
			return nil, err
		}
		out[v] = s
	}
	return out, rows.Err()
}

// lockedConn takes the migration advisory lock on a dedicated connection, so concurrent API and
// worker start-ups migrate one at a time.
func lockedConn(ctx context.Context, db *sql.DB) (*sql.Conn, func(), error) {
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := c.ExecContext(ctx, "SELECT pg_advisory_lock(hashtext('rolloutlab-metadata-migrate'))"); err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	if _, err := c.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+digestTable+
		" (version bigint PRIMARY KEY, name text NOT NULL, sha256 text NOT NULL, recorded_at timestamptz NOT NULL DEFAULT now())"); err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	return c, func() {
		_, _ = c.ExecContext(context.Background(), "SELECT pg_advisory_unlock(hashtext('rolloutlab-metadata-migrate'))")
		_ = c.Close()
	}, nil
}

func recordDigests(ctx context.Context, c *sql.Conn, versions []int64, manifest map[int64]Migration) error {
	for _, v := range versions {
		m := manifest[v]
		if _, err := c.ExecContext(ctx, "INSERT INTO "+digestTable+" (version, name, sha256) VALUES ($1, $2, $3) ON CONFLICT (version) DO NOTHING",
			v, m.Name, m.SHA256); err != nil {
			return err
		}
	}
	return nil
}

// verifyDB checks the database against the manifest and returns the versions to adopt.
func verifyDB(ctx context.Context, c *sql.Conn, manifest map[int64]Migration) ([]int64, error) {
	applied, err := appliedVersions(ctx, c)
	if err != nil {
		return nil, err
	}
	rec, err := recordedDigests(ctx, c)
	if err != nil {
		return nil, err
	}
	return checkApplied(applied, rec, manifest)
}

func migrateDB(ctx context.Context, db *sql.DB) error {
	manifest, err := loadManifest(migrations)
	if err != nil {
		return err
	}
	if err := gooseInit(); err != nil {
		return err
	}
	c, unlock, err := lockedConn(ctx, db)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := verifyDB(ctx, c, manifest); err != nil {
		return err
	}
	if err := goose.UpContext(ctx, db, migrationsDir); err != nil {
		return err
	}
	applied, err := appliedVersions(ctx, c)
	if err != nil {
		return err
	}
	return recordDigests(ctx, c, applied, manifest)
}

// MigrationState is one row of MigrationStatus.
type MigrationState struct {
	Migration
	Applied  bool   `json:"applied"`
	Recorded string `json:"recordedSha256,omitempty"`
}

// MigrationStatus lists the manifest with the database's applied state and recorded digests, and
// returns the verification error the next start-up would refuse with (nil when it would start).
func MigrationStatus(ctx context.Context, dsn string) ([]MigrationState, error, error) {
	manifest, err := loadManifest(migrations)
	if err != nil {
		return nil, nil, err
	}
	db, err := openDSN(dsn)
	if err != nil {
		return nil, nil, err
	}
	defer db.Close()
	c, unlock, err := lockedConn(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	applied, err := appliedVersions(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	rec, err := recordedDigests(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	_, verr := checkApplied(applied, rec, manifest)
	isApplied := map[int64]bool{}
	for _, v := range applied {
		isApplied[v] = true
	}
	var out []MigrationState
	for _, m := range manifest {
		out = append(out, MigrationState{Migration: m, Applied: isApplied[m.Version], Recorded: rec[m.Version]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, verr, nil
}

// MigrateDown rolls the metadata schema back to version to with the migrations' Down sections
// (docs/operations/upgrade.md). It refuses when the database fails verification. Only migrations
// whose Down keeps data (such as 00002) are safe this way; otherwise restore the backup.
func MigrateDown(ctx context.Context, dsn string, to int64) error {
	manifest, err := loadManifest(migrations)
	if err != nil {
		return err
	}
	if _, ok := manifest[to]; !ok && to != 0 {
		return domain.E(domain.CodeInvalidInput, "unknown target version %d", to)
	}
	db, err := openDSN(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := gooseInit(); err != nil {
		return err
	}
	c, unlock, err := lockedConn(ctx, db)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := verifyDB(ctx, c, manifest); err != nil {
		return err
	}
	if err := goose.DownToContext(ctx, db, migrationsDir, to); err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, "DELETE FROM "+digestTable+" WHERE version > $1", to)
	return err
}
