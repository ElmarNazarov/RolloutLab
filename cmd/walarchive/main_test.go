package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/pitr"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// RL-NFR-11: exit codes are what archive_command/restore_command need: 1 for a missing segment
// (end of archive), above 125 for corruption so recovery aborts instead of promoting early.
func TestRunExitCodes(t *testing.T) {
	ctx := context.Background()
	obj := storage.NewMemObjectStore()
	dir := t.TempDir()
	open := func(context.Context, func(string) string) (*pitr.Archive, error) {
		return &pitr.Archive{Obj: obj, Spool: filepath.Join(dir, "spool")}, nil
	}
	var out, errb bytes.Buffer
	r := func(stdin string, args ...string) int {
		out.Reset()
		errb.Reset()
		return run(ctx, args, strings.NewReader(stdin), &out, &errb, func(string) string { return "" }, open)
	}
	seg := "000000010000000000000001"
	src := filepath.Join(dir, seg)
	_ = os.WriteFile(src, []byte("segment"), 0o600)
	if c := r("", "push", src, seg); c != exitOK {
		t.Fatalf("push %d %s", c, errb.String())
	}
	dst := filepath.Join(dir, "RECOVERYXLOG")
	if c := r("", "fetch", seg, dst); c != exitOK {
		t.Fatalf("fetch %d %s", c, errb.String())
	}
	if c := r("", "fetch", "000000010000000000000002", dst); c != exitNotFound {
		t.Fatalf("missing: %d", c)
	}
	obj.Corrupt(seg, []byte("segmenX"))
	obj.Corrupt("wal/"+seg, []byte("segmenX"))
	if c := r("", "fetch", seg, dst); c != exitAbort {
		t.Fatalf("corrupt: %d %s", c, errb.String())
	}
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	for _, n := range []string{"PG_VERSION", "global/pg_control"} {
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: 2})
		_, _ = tw.Write([]byte("17"))
	}
	_ = tw.Close()
	baseTar := tb.String()
	if c := r(baseTar, "base-push", "base-1"); c != exitOK || !strings.HasPrefix(out.String(), "base-1 sha256:") {
		t.Fatalf("base-push %d %q %s", c, out.String(), errb.String())
	}
	if c := r("", "base-list"); c != exitOK || out.String() != "base-1\n" {
		t.Fatalf("base-list %d %q", c, out.String())
	}
	if c := r("", "base-fetch", "latest"); c != exitOK || out.String() != baseTar {
		t.Fatalf("base-fetch %d %q", c, out.String())
	}
	for _, args := range [][]string{nil, {"push", src}, {"nope"}, {"base-push", "a", "b"}, {"base-list", "x"}} {
		if c := r("", args...); c != exitUsage {
			t.Errorf("%v: %d", args, c)
		}
	}
	broken := func(context.Context, func(string) string) (*pitr.Archive, error) {
		return nil, errors.New("unreachable")
	}
	if c := run(ctx, []string{"fetch", seg, dst}, nil, &out, &errb, nil, broken); c != exitAbort {
		t.Fatalf("unreachable fetch: %d", c)
	}
	if c := run(ctx, []string{"push", src, seg}, nil, &out, &errb, nil, broken); c != exitNotFound {
		t.Fatalf("unreachable push must be retryable: %d", c)
	}
}
