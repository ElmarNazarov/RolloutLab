package storage

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// §13 artifact-corruption alert: a CAS read whose bytes no longer match the digest fails with
// ErrCorrupt and is reported to the observer exactly once; a clean read is not reported.
func TestObservedCASReportsCorruption(t *testing.T) {
	ctx := context.Background()
	fs, err := NewFSCAS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	c := ObserveCAS(fs, func(op string) { ops = append(ops, op) })
	good, _ := PutBytes(ctx, c, []byte("good"))
	bad, _ := PutBytes(ctx, c, []byte("bad"))
	if b, err := ReadAll(ctx, c, good); err != nil || string(b) != "good" {
		t.Fatalf("clean read: %q %v", b, err)
	}
	p, _ := fs.path(bad)
	_ = os.Chmod(p, 0o600)
	if err := os.WriteFile(p, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = ReadAll(ctx, c, bad)
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("tampered read: %v, want ErrCorrupt", err)
	}
	if len(ops) != 1 || ops[0] != "get" {
		t.Fatalf("observer calls %v, want [get]", ops)
	}
	if ok, err := c.Has(ctx, good); !ok || err != nil {
		t.Fatalf("Has: %v %v", ok, err)
	}
	if err := c.Delete(ctx, bad); err != nil {
		t.Fatal(err)
	}
	if ObserveCAS(fs, nil) != CAS(fs) {
		t.Fatal("a nil observer must return the CAS unchanged")
	}
}

// TestObservedS3CASReportsCorruption: the S3 CAS read verification (tampered bytes and a
// mismatched recorded digest) wraps ErrCorrupt, so the artifact-integrity metric counts S3
// corruption as it does file CAS corruption (RL-NFR-08, RL-NFR-20).
func TestObservedS3CASReportsCorruption(t *testing.T) {
	ctx := context.Background()
	base, obj := newTestS3CAS(t)
	var reported []string
	c := ObserveCAS(base, func(op string) { reported = append(reported, op) })
	d, err := PutBytes(ctx, c, []byte("original"))
	if err != nil {
		t.Fatal(err)
	}
	obj.Corrupt(base.key(d), []byte("tampered"))
	if _, err := ReadAll(ctx, c, d); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("tampered S3 read: %v, want ErrCorrupt", err)
	}
	d2, _ := PutBytes(ctx, c, []byte("x"))
	_ = obj.Put(ctx, base.key(d2), strings.NewReader("x"), 1, map[string]string{"sha256": strings.Repeat("0", 64)})
	if _, err := c.Get(ctx, d2); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("mismatched metadata: %v, want ErrCorrupt", err)
	}
	if len(reported) != 2 || reported[0] != "get" || reported[1] != "get" {
		t.Fatalf("reported %v, want two get", reported)
	}
}
