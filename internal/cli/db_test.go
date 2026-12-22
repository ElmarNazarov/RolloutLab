package cli

import (
	"os"
	"strings"
	"testing"
)

// Master §13, RL-NFR-20: db status/downgrade need a PostgreSQL install and an explicit confirmation.
func TestDBCommandGuards(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	dir := t.TempDir()
	if code, _ := run(t, dir, "db", "status"); code != ExitPolicy {
		t.Fatalf("status without PostgreSQL: %d", code)
	}
	if code, _ := run(t, dir, "db", "downgrade", "--yes"); code != ExitPolicy {
		t.Fatalf("downgrade without --to: %d", code)
	}
	if code, _ := run(t, dir, "db", "downgrade", "--to", "1"); code != ExitPolicy {
		t.Fatalf("downgrade without --yes: %d", code)
	}
}

func TestDBStatusPG(t *testing.T) {
	dsn := os.Getenv("ROLLOUTLAB_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("ROLLOUTLAB_TEST_PG_DSN not set")
	}
	t.Setenv("ROLLOUTLAB_DATABASE_URL", dsn)
	code, out := run(t, t.TempDir(), "-o", "json", "db", "status")
	if code != 0 || !strings.Contains(out, "\"accepted\": true") || !strings.Contains(out, "00001_metadata_v1.sql") {
		t.Fatalf("db status: %d %s", code, out)
	}
}
