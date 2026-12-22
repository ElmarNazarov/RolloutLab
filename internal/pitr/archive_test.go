package pitr

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// RL-NFR-11: WAL archive and base backups for point-in-time recovery of the metadata database.

const seg = "000000010000000000000003"

func newArchive(t *testing.T) (*Archive, *storage.MemObjectStore, string) {
	t.Helper()
	obj := storage.NewMemObjectStore()
	dir := t.TempDir()
	return &Archive{Obj: obj, Prefix: "pitr/", Spool: filepath.Join(dir, "spool")}, obj, dir
}

func TestValidWALName(t *testing.T) {
	for _, ok := range []string{seg, seg + ".partial", seg + ".00000028.backup", "00000002.history"} {
		if !ValidWALName(ok) {
			t.Errorf("%s rejected", ok)
		}
	}
	for _, bad := range []string{"", "../" + seg, seg + "/x", "00000001000000000000000g", "x.history", seg + ".gz", "0000000100000000000000ab"} {
		if ValidWALName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPushFetchWAL(t *testing.T) {
	ctx := context.Background()
	a, obj, dir := newArchive(t)
	src := filepath.Join(dir, seg)
	data := bytes.Repeat([]byte{7}, 4096)
	_ = os.WriteFile(src, data, 0o600)
	if err := a.PushWAL(ctx, src, seg); err != nil {
		t.Fatal(err)
	}
	// Re-archiving identical bytes is a success (PostgreSQL may retry after a crash).
	if err := a.PushWAL(ctx, src, seg); err != nil || obj.Puts != 1 {
		t.Fatalf("idempotent push: %v puts=%d", err, obj.Puts)
	}
	// Different bytes under an archived name are refused.
	_ = os.WriteFile(src, []byte("other"), 0o600)
	if err := a.PushWAL(ctx, src, seg); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("overwrite: %v", err)
	}
	dest := filepath.Join(dir, "pg_wal", "RECOVERYXLOG")
	_ = os.MkdirAll(filepath.Dir(dest), 0o700)
	if err := a.FetchWAL(ctx, seg, dest); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); !bytes.Equal(b, data) {
		t.Fatal("fetched bytes differ")
	}
	if err := a.FetchWAL(ctx, "000000010000000000000009", dest); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("missing segment: %v", err)
	}
	if err := a.PushWAL(ctx, src, "../../etc/passwd"); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("bad name: %v", err)
	}
}

func TestFetchWALRejectsCorruption(t *testing.T) {
	ctx := context.Background()
	a, obj, dir := newArchive(t)
	src := filepath.Join(dir, seg)
	_ = os.WriteFile(src, []byte("wal bytes"), 0o600)
	if err := a.PushWAL(ctx, src, seg); err != nil {
		t.Fatal(err)
	}
	obj.Corrupt("pitr/wal/"+seg, []byte("wal bytez"))
	dest := filepath.Join(dir, "out")
	if err := a.FetchWAL(ctx, seg, dest); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("corruption: %v", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("a corrupt segment reached the destination")
	}
	// An object without a recorded digest is not trusted either.
	_ = obj.Put(ctx, "pitr/wal/00000002.history", strings.NewReader("x"), 1, nil)
	if err := a.FetchWAL(ctx, "00000002.history", dest); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("no digest: %v", err)
	}
}

// pgTar builds a minimal data-directory tar; truncate cuts it short.
func pgTar(t *testing.T, marker string, truncate bool) string {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range []struct{ name, body string }{{"PG_VERSION", "17\n"}, {"global/pg_control", marker}, {"base/1/1259", strings.Repeat("x", 2048)}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o600, Size: int64(len(f.body))})
		_, _ = tw.Write([]byte(f.body))
	}
	_ = tw.Close()
	if truncate {
		return b.String()[:b.Len()/2]
	}
	return b.String()
}

func TestBaseBackups(t *testing.T) {
	ctx := context.Background()
	a, obj, _ := newArchive(t)
	if _, err := a.FetchBase(ctx, "latest", &bytes.Buffer{}); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("no bases: %v", err)
	}
	tar1, tar2 := pgTar(t, "one", false), pgTar(t, "two", false)
	if _, _, err := a.PushBase(ctx, strings.NewReader(tar1), "base-20261201T000000Z"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.PushBase(ctx, strings.NewReader(tar2), "base-20261202T000000Z"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.PushBase(ctx, strings.NewReader(tar1), "base-20261202T000000Z"); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("duplicate label: %v", err)
	}
	// A truncated stream (failed pg_basebackup) or a tar without a data directory is refused.
	if _, _, err := a.PushBase(ctx, strings.NewReader(pgTar(t, "x", true)), "base-trunc"); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("truncated: %v", err)
	}
	if _, _, err := a.PushBase(ctx, strings.NewReader("not a tar at all, just text that is long enough"), "base-junk"); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("junk: %v", err)
	}
	if _, _, err := a.PushBase(ctx, strings.NewReader(""), ""); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("empty: %v", err)
	}
	if _, _, err := a.PushBase(ctx, strings.NewReader("x"), "../x"); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("bad label: %v", err)
	}
	var out bytes.Buffer
	l, err := a.FetchBase(ctx, "latest", &out)
	if err != nil || l != "base-20261202T000000Z" || out.String() != tar2 {
		t.Fatalf("latest: %s %q %v", l, out.String(), err)
	}
	obj.Corrupt("pitr/base/base-20261201T000000Z.tar", []byte(pgTar(t, "evil", false)))
	out.Reset()
	if _, err := a.FetchBase(ctx, "base-20261201T000000Z", &out); !errors.Is(err, ErrIntegrity) || out.Len() != 0 {
		t.Fatalf("corrupt base reached the writer: %v %q", err, out.String())
	}
	bases, _ := a.Bases(ctx)
	if len(bases) != 2 {
		t.Fatalf("bases %v", bases)
	}
	if ents, _ := os.ReadDir(a.Spool); len(ents) != 0 {
		t.Fatalf("spool not cleaned: %v", ents)
	}
}

// TestArchiveMinIO runs the archive against a real S3-compatible server (scripts/drills/s3-cas-test.sh).
func TestArchiveMinIO(t *testing.T) {
	cfg, ok, err := storage.S3ConfigFromEnv("ROLLOUTLAB_TEST_S3_", nil)
	if !ok {
		t.Skip("ROLLOUTLAB_TEST_S3_ENDPOINT not set")
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cfg.CreateBucket = true
	cfg.Prefix = "pitr-test/"
	obj, err := storage.WaitS3ObjectStore(ctx, cfg, 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	a := &Archive{Obj: obj, Prefix: cfg.Prefix, Spool: filepath.Join(dir, "spool")}
	src := filepath.Join(dir, seg)
	data := bytes.Repeat([]byte("wal"), 16<<20/3) // about one 16 MiB segment
	_ = os.WriteFile(src, data, 0o600)
	if err := a.PushWAL(ctx, src, seg); err != nil {
		t.Fatal(err)
	}
	if err := a.PushWAL(ctx, src, seg); err != nil {
		t.Fatalf("idempotent push: %v", err)
	}
	_ = os.WriteFile(src, []byte("different"), 0o600)
	if err := a.PushWAL(ctx, src, seg); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("overwrite: %v", err)
	}
	dest := filepath.Join(dir, "RECOVERYXLOG")
	if err := a.FetchWAL(ctx, seg, dest); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); !bytes.Equal(b, data) {
		t.Fatal("fetched segment differs")
	}
	if err := a.FetchWAL(ctx, "0000000100000000000000FF", dest); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("missing: %v", err)
	}
	label := "base-minio-" + time.Now().UTC().Format("20060102T150405.000000000Z")
	tb := pgTar(t, "minio", false)
	if _, _, err := a.PushBase(ctx, strings.NewReader(tb), label); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if l, err := a.FetchBase(ctx, "latest", &out); err != nil || l != label || out.String() != tb {
		t.Fatalf("latest base %s %v", l, err)
	}
	_ = obj.Put(ctx, cfg.Prefix+"wal/"+seg, strings.NewReader("tampered"), 8, map[string]string{"sha256": strings.Repeat("0", 64)})
	if err := a.FetchWAL(ctx, seg, dest); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("tampering: %v", err)
	}
	for _, k := range []string{"wal/" + seg, "base/" + label + ".tar"} {
		_ = obj.Remove(ctx, cfg.Prefix+k)
	}
}
