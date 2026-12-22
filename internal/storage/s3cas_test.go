package storage

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RL-NFR-20 (team profile S3-compatible CAS): content addressed by SHA-256, verified on read.

func newTestS3CAS(t *testing.T) (*S3CAS, *MemObjectStore) {
	t.Helper()
	obj := NewMemObjectStore()
	return NewS3CAS(obj, "cas/", t.TempDir()), obj
}

func TestS3CASRoundTripMatchesFSCAS(t *testing.T) {
	ctx := context.Background()
	c, obj := newTestS3CAS(t)
	fs, err := NewFSCAS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d, n, err := c.Put(ctx, strings.NewReader("evidence"))
	if err != nil || n != 8 || !ValidDigest(d) {
		t.Fatalf("put: %s %d %v", d, n, err)
	}
	fd, _, _ := fs.Put(ctx, strings.NewReader("evidence"))
	if d != fd {
		t.Fatalf("S3 and FS digests differ: %s %s", d, fd)
	}
	h := d[len("sha256:"):]
	keys, _ := obj.List(ctx, "")
	if len(keys) != 1 || keys[0] != "cas/sha256/"+h[:2]+"/"+h[2:] {
		t.Fatalf("keys %v", keys)
	}
	_, meta, _ := obj.Stat(ctx, keys[0])
	if meta["sha256"] != h {
		t.Fatalf("meta %v", meta)
	}
	b, err := ReadAll(ctx, c, d)
	if err != nil || string(b) != "evidence" {
		t.Fatalf("read %q %v", b, err)
	}
	if ok, err := c.Has(ctx, d); !ok || err != nil {
		t.Fatalf("has %v %v", ok, err)
	}
}

func TestS3CASPutIsIdempotent(t *testing.T) {
	ctx := context.Background()
	c, obj := newTestS3CAS(t)
	for i := 0; i < 3; i++ {
		if _, err := PutBytes(ctx, c, []byte("same")); err != nil {
			t.Fatal(err)
		}
	}
	if obj.Puts != 1 {
		t.Fatalf("uploaded %d times, want 1", obj.Puts)
	}
}

func TestS3CASPutHealsWrongSizedObject(t *testing.T) {
	ctx := context.Background()
	c, obj := newTestS3CAS(t)
	d, _ := PutBytes(ctx, c, []byte("payload"))
	obj.Corrupt(c.key(d), []byte("pay"))
	if _, err := PutBytes(ctx, c, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadAll(ctx, c, d); err != nil || string(b) != "payload" {
		t.Fatalf("not healed: %q %v", b, err)
	}
}

func TestS3CASDetectsCorruptionOnRead(t *testing.T) {
	ctx := context.Background()
	c, obj := newTestS3CAS(t)
	d, _ := PutBytes(ctx, c, []byte("original"))
	obj.Corrupt(c.key(d), []byte("tampered"))
	_, err := ReadAll(ctx, c, d)
	if err == nil || !strings.Contains(err.Error(), "artifact corruption") {
		t.Fatalf("corruption not detected: %v", err)
	}
}

func TestS3CASRejectsMismatchedMetadata(t *testing.T) {
	ctx := context.Background()
	c, obj := newTestS3CAS(t)
	d, _ := PutBytes(ctx, c, []byte("x"))
	// An object placed under the key by something else, with another recorded digest.
	_ = obj.Put(ctx, c.key(d), strings.NewReader("x"), 1, map[string]string{"sha256": strings.Repeat("0", 64)})
	if _, err := c.Get(ctx, d); err == nil || !strings.Contains(err.Error(), "artifact corruption") {
		t.Fatalf("mismatched metadata accepted: %v", err)
	}
}

func TestS3CASMissingInvalidDeleteAndLimit(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestS3CAS(t)
	missing := "sha256:" + strings.Repeat("a", 64)
	if _, err := c.Get(ctx, missing); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("missing: %v", err)
	}
	if ok, err := c.Has(ctx, missing); ok || err != nil {
		t.Fatalf("has missing: %v %v", ok, err)
	}
	if _, err := c.Get(ctx, "sha256:../../etc"); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("invalid digest: %v", err)
	}
	if err := c.Delete(ctx, missing); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
	d, _ := PutBytes(ctx, c, []byte("gone"))
	if err := c.Delete(ctx, d); err != nil {
		t.Fatal(err)
	}
	if ok, _ := c.Has(ctx, d); ok {
		t.Fatal("still present after delete")
	}
	c.max = 4
	if _, _, err := c.Put(ctx, bytes.NewReader([]byte("12345"))); domain.CodeOf(err) != domain.CodeResourceLimit {
		t.Fatalf("limit: %v", err)
	}
	// The spool directory is left empty.
	if ents, _ := os.ReadDir(c.spool); len(ents) != 0 {
		t.Fatalf("spool not cleaned: %v", ents)
	}
}

func TestS3ConfigFromEnv(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "sk")
	_ = os.WriteFile(secret, []byte("s3cr3t\n"), 0o600)
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if _, ok, err := S3ConfigFromEnv("X_", env(nil)); ok || err != nil {
		t.Fatalf("unset: %v %v", ok, err)
	}
	cfg, ok, err := S3ConfigFromEnv("X_", env(map[string]string{
		"X_ENDPOINT": "http://minio:9000", "X_BUCKET": "cas", "X_ACCESS_KEY": "ak", "X_SECRET_KEY_FILE": secret, "X_KEY_PREFIX": "/team",
	}))
	if !ok || err != nil || cfg.Secure || cfg.Endpoint != "minio:9000" || cfg.SecretKey != "s3cr3t" || cfg.Prefix != "team/" {
		t.Fatalf("http endpoint: %+v %v %v", cfg, ok, err)
	}
	cfg, _, err = S3ConfigFromEnv("X_", env(map[string]string{"X_ENDPOINT": "s3.example.test", "X_BUCKET": "b", "X_ACCESS_KEY": "a", "X_SECRET_KEY": "s"}))
	if err != nil || !cfg.Secure {
		t.Fatalf("bare endpoint must use TLS: %+v %v", cfg, err)
	}
	for name, m := range map[string]map[string]string{
		"no bucket":     {"X_ENDPOINT": "m:9000", "X_ACCESS_KEY": "a", "X_SECRET_KEY": "s"},
		"no keys":       {"X_ENDPOINT": "m:9000", "X_BUCKET": "b"},
		"path":          {"X_ENDPOINT": "http://m:9000/bucket", "X_BUCKET": "b", "X_ACCESS_KEY": "a", "X_SECRET_KEY": "s"},
		"scheme":        {"X_ENDPOINT": "ftp://m", "X_BUCKET": "b", "X_ACCESS_KEY": "a", "X_SECRET_KEY": "s"},
		"userinfo":      {"X_ENDPOINT": "http://u:p@m", "X_BUCKET": "b", "X_ACCESS_KEY": "a", "X_SECRET_KEY": "s"},
		"bare path":     {"X_ENDPOINT": "m:9000/x", "X_BUCKET": "b", "X_ACCESS_KEY": "a", "X_SECRET_KEY": "s"},
		"unreadable sk": {"X_ENDPOINT": "m:9000", "X_BUCKET": "b", "X_ACCESS_KEY": "a", "X_SECRET_KEY_FILE": filepath.Join(dir, "nope")},
	} {
		if _, ok, err := S3ConfigFromEnv("X_", env(m)); !ok || err == nil {
			t.Errorf("%s: want error, got ok=%v err=%v", name, ok, err)
		}
	}
}

// TestS3CASMinIO runs against a real S3-compatible server (scripts/drills/s3-cas-test.sh starts a
// pinned MinIO). Set ROLLOUTLAB_TEST_S3_ENDPOINT, _BUCKET, _ACCESS_KEY and _SECRET_KEY.
func TestS3CASMinIO(t *testing.T) {
	cfg, ok, err := S3ConfigFromEnv("ROLLOUTLAB_TEST_S3_", nil)
	if !ok {
		t.Skip("ROLLOUTLAB_TEST_S3_ENDPOINT not set")
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cfg.CreateBucket = true
	obj, err := WaitS3ObjectStore(ctx, cfg, 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	missing := cfg
	missing.Bucket = "rolloutlab-missing-bucket"
	missing.CreateBucket = false
	if _, err := NewS3ObjectStore(ctx, missing); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a missing bucket must fail start-up without CREATE_BUCKET: %v", err)
	}
	c := NewS3CAS(obj, cfg.Prefix, t.TempDir())
	payload := bytes.Repeat([]byte("rolloutlab evidence "), 1<<16) // 1.25 MiB
	d, n, err := c.Put(ctx, bytes.NewReader(payload))
	if err != nil || n != int64(len(payload)) {
		t.Fatalf("put: %v", err)
	}
	if _, _, err := c.Put(ctx, bytes.NewReader(payload)); err != nil {
		t.Fatalf("idempotent put: %v", err)
	}
	b, err := ReadAll(ctx, c, d)
	if err != nil || !bytes.Equal(b, payload) {
		t.Fatalf("read back: %v", err)
	}
	_, meta, err := obj.Stat(ctx, c.key(d))
	if err != nil || "sha256:"+meta["sha256"] != d {
		t.Fatalf("stat metadata %v %v", meta, err)
	}
	// Tamper with the stored object directly: reads must fail.
	if err := obj.Put(ctx, c.key(d), bytes.NewReader([]byte("tampered")), 8, map[string]string{"sha256": d[len("sha256:"):]}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAll(ctx, c, d); err == nil || !strings.Contains(err.Error(), "artifact corruption") {
		t.Fatalf("tampering not detected: %v", err)
	}
	if err := c.Delete(ctx, d); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Has(ctx, d); ok || err != nil {
		t.Fatalf("after delete: %v %v", ok, err)
	}
	if _, err := c.Get(ctx, d); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("get deleted: %v", err)
	}
	rc, _, err := obj.Get(ctx, "no/such/key")
	if domain.CodeOf(err) != domain.CodeNotFound {
		if rc != nil {
			_, _ = io.Copy(io.Discard, rc)
		}
		t.Fatalf("missing key: %v", err)
	}
}
