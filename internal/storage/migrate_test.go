package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// Master §13 signed migrations, RL-NFR-20 upgrade/rollback: the metadata schema migrations are
// pinned by SHA-256 and the database must match them.

func sumOf(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func manifestFS(files map[string]string, sums string) fstest.MapFS {
	fsys := fstest.MapFS{"migrations/SHA256SUMS": {Data: []byte(sums)}}
	for n, b := range files {
		fsys["migrations/"+n] = &fstest.MapFile{Data: []byte(b)}
	}
	return fsys
}

func TestEmbeddedMigrationsMatchManifest(t *testing.T) {
	m, err := loadManifest(migrations)
	if err != nil {
		t.Fatal(err)
	}
	if len(m) < 2 || m[1].Name != "00001_metadata_v1.sql" {
		t.Fatalf("manifest %v", m)
	}
}

// Migrations released in 0.1.0 are frozen: editing one is never allowed, only adding new ones.
func TestReleasedMigrationsAreFrozen(t *testing.T) {
	m, err := loadManifest(migrations)
	if err != nil {
		t.Fatal(err)
	}
	released := map[int64]string{
		1: "8f15b3030a1f998c9e789871cf35d7b2422fc38c2280e862bab80c8214f83c9f",
		2: "8c29d9cff8b55b04e7bedda6da0eb93dcf4e2eb005e3b67e8b09165e985368a5",
	}
	for v, sum := range released {
		if m[v].SHA256 != sum {
			t.Errorf("released migration %d changed: %s, released %s", v, m[v].SHA256, sum)
		}
	}
}

func TestLoadManifestRejects(t *testing.T) {
	a, b := "-- +goose Up\nSELECT 1;\n", "-- +goose Up\nSELECT 2;\n"
	ok := fmt.Sprintf("%s  00001_a.sql\n%s  00002_b.sql\n", sumOf(a), sumOf(b))
	if m, err := loadManifest(manifestFS(map[string]string{"00001_a.sql": a, "00002_b.sql": b}, ok)); err != nil || len(m) != 2 {
		t.Fatalf("valid manifest: %v %v", m, err)
	}
	if _, err := loadManifest(manifestFS(map[string]string{"00001_a.sql": a, "00002_b.sql": b}, strings.ReplaceAll(ok, "  0", " *0"))); err != nil {
		t.Fatalf("binary marker: %v", err)
	}
	for name, c := range map[string]struct {
		files map[string]string
		sums  string
	}{
		"modified":   {map[string]string{"00001_a.sql": a + "-- edit\n", "00002_b.sql": b}, ok},
		"unlisted":   {map[string]string{"00001_a.sql": a, "00002_b.sql": b, "00003_c.sql": "x"}, ok},
		"missing":    {map[string]string{"00001_a.sql": a}, ok},
		"malformed":  {map[string]string{"00001_a.sql": a}, "nonsense\n"},
		"bad name":   {map[string]string{"1_a.sql": a}, sumOf(a) + "  1_a.sql\n"},
		"duplicate":  {map[string]string{"00001_a.sql": a, "00001_b.sql": b}, fmt.Sprintf("%s  00001_a.sql\n%s  00001_b.sql\n", sumOf(a), sumOf(b))},
		"no sums":    {map[string]string{"00001_a.sql": a}, ""},
		"bad digest": {map[string]string{"00001_a.sql": a}, strings.Repeat("z", 64) + "  00001_a.sql\n"},
	} {
		fsys := manifestFS(c.files, c.sums)
		if name == "no sums" {
			delete(fsys, "migrations/SHA256SUMS")
		}
		if _, err := loadManifest(fsys); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCheckApplied(t *testing.T) {
	man := map[int64]Migration{1: {1, "00001_a.sql", "aa"}, 2: {2, "00002_b.sql", "bb"}}
	adopt, err := checkApplied([]int64{1, 2}, map[int64]string{1: "aa"}, man)
	if err != nil || len(adopt) != 1 || adopt[0] != 2 {
		t.Fatalf("adopt: %v %v", adopt, err)
	}
	if _, err := checkApplied([]int64{1, 2}, map[int64]string{1: "aa", 2: "XX"}, man); domain.CodeOf(err) != domain.CodeConflict || !strings.Contains(err.Error(), "modified") {
		t.Fatalf("modified: %v", err)
	}
	if _, err := checkApplied([]int64{1, 2, 3}, nil, man); domain.CodeOf(err) != domain.CodeConflict || !strings.Contains(err.Error(), "newer than this RolloutLab") {
		t.Fatalf("newer: %v", err)
	}
	if adopt, err := checkApplied(nil, nil, man); err != nil || len(adopt) != 0 {
		t.Fatalf("fresh: %v %v", adopt, err)
	}
}

// freshDatabase creates a private database next to ROLLOUTLAB_TEST_PG_DSN (other packages' PG
// tests share that one) and drops it afterwards.
func freshDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ROLLOUTLAB_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("ROLLOUTLAB_TEST_PG_DSN not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("rl_migrate_%d", os.Getpid())
	_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = conn.Close(context.Background())
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func TestMigrationDigestsPG(t *testing.T) {
	dsn := freshDatabase(t)
	ctx := context.Background()
	if err := Migrate(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, dsn); err != nil {
		t.Fatalf("second start: %v", err)
	}
	st, verr, err := MigrationStatus(ctx, dsn)
	if err != nil || verr != nil {
		t.Fatalf("status: %v %v", err, verr)
	}
	for _, s := range st {
		if !s.Applied || s.Recorded != s.SHA256 {
			t.Fatalf("not applied/recorded: %+v", s)
		}
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	exec := func(q string) {
		t.Helper()
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// A migration recorded with another digest (edited after it was applied) refuses start-up.
	exec("UPDATE " + digestTable + " SET sha256 = repeat('0', 64) WHERE version = 2")
	if err := Migrate(ctx, dsn); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("modified migration accepted: %v", err)
	}
	if _, verr, _ := MigrationStatus(ctx, dsn); verr == nil {
		t.Fatal("status must report the verification failure")
	}
	exec("DELETE FROM " + digestTable)
	// Pre-digest installs (0.1.0) adopt the manifest's digests on first start.
	if err := Migrate(ctx, dsn); err != nil {
		t.Fatalf("adoption: %v", err)
	}
	var n int
	_ = conn.QueryRow(ctx, "SELECT count(*) FROM "+digestTable).Scan(&n)
	if n != len(st) {
		t.Fatalf("adopted %d of %d", n, len(st))
	}
	// A schema applied by a newer release refuses an older binary, and refuses a downgrade.
	exec("INSERT INTO goose_db_version (version_id, is_applied) VALUES (99999, true)")
	if err := Migrate(ctx, dsn); domain.CodeOf(err) != domain.CodeConflict || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("newer schema accepted: %v", err)
	}
	if err := MigrateDown(ctx, dsn, 1); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("downgrade of an unknown schema: %v", err)
	}
	exec("DELETE FROM goose_db_version WHERE version_id = 99999")

	// Tested downgrade path: 00002 down keeps data, and upgrading again restores the constraints.
	exec(`INSERT INTO projects (id, project_id, doc) VALUES ('keep', 'keep', '{"id":"keep"}')`)
	if err := MigrateDown(ctx, dsn, 1); err != nil {
		t.Fatal(err)
	}
	fk := func() bool {
		var ok bool
		_ = conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'membership_project_fk')").Scan(&ok)
		return ok
	}
	if fk() {
		t.Fatal("00002 not rolled back")
	}
	_ = conn.QueryRow(ctx, "SELECT count(*) FROM "+digestTable+" WHERE version > 1").Scan(&n)
	if n != 0 {
		t.Fatal("digest of a rolled-back migration kept")
	}
	if err := Migrate(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	if !fk() {
		t.Fatal("00002 not re-applied")
	}
	_ = conn.QueryRow(ctx, "SELECT count(*) FROM projects WHERE id = 'keep'").Scan(&n)
	if n != 1 {
		t.Fatal("data lost across downgrade and upgrade")
	}
	if err := MigrateDown(ctx, dsn, 42); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("unknown target: %v", err)
	}
}
