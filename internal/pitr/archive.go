// Package pitr archives PostgreSQL WAL segments and base backups of the metadata database to an
// S3-compatible object store and fetches them back for point-in-time recovery (RL-NFR-11, Master
// §17 "optional PITR profile"). It is used by the rolloutlab-walarchive binary that runs as the
// metadata server's archive_command and restore_command. Every object carries its SHA-256 and is
// verified before PostgreSQL sees it; an existing archived segment is never overwritten with
// different bytes.
package pitr

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// MaxWALBytes bounds one archived file (default wal_segment_size is 16 MiB; the largest allowed is 1 GiB).
const MaxWALBytes = 1 << 30

// MaxBaseBytes bounds one base backup tar.
const MaxBaseBytes = 1 << 40

// ErrIntegrity marks an archived object whose bytes do not match its recorded SHA-256.
var ErrIntegrity = errors.New("pitr archive integrity failure")

// WAL segment, partial segment, backup history and timeline history file names.
var walNameRe = regexp.MustCompile(`^([0-9A-F]{24}(\.partial|\.[0-9A-F]{8}\.backup)?|[0-9A-F]{8}\.history)$`)
var labelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// Archive stores WAL under <prefix>wal/<name> and base backups under <prefix>base/<label>.tar.
type Archive struct {
	Obj    storage.ObjectStore
	Prefix string
	Spool  string // local directory for staging; empty = os.TempDir()
}

func (a *Archive) walKey(name string) string   { return a.Prefix + "wal/" + name }
func (a *Archive) baseKey(label string) string { return a.Prefix + "base/" + label + ".tar" }
func (a *Archive) spoolDir() string {
	if a.Spool != "" {
		return a.Spool
	}
	return os.TempDir()
}

// ValidWALName reports whether name is a file name PostgreSQL archives.
func ValidWALName(name string) bool { return walNameRe.MatchString(name) }

func fileSum(path string, max int64) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, max+1))
	if err != nil {
		return "", 0, err
	}
	if n > max {
		return "", 0, domain.E(domain.CodeResourceLimit, "%s exceeds %d bytes", path, max)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// PushWAL archives the file at path as name (archive_command "%p %f"). Pushing the same bytes
// again succeeds; pushing different bytes under an archived name fails, as PostgreSQL requires.
func (a *Archive) PushWAL(ctx context.Context, path, name string) error {
	if !ValidWALName(name) {
		return domain.E(domain.CodeInvalidInput, "not a WAL file name: %q", name)
	}
	sum, n, err := fileSum(path, MaxWALBytes)
	if err != nil {
		return err
	}
	key := a.walKey(name)
	size, meta, err := a.Obj.Stat(ctx, key)
	switch {
	case err == nil && size == n && meta["sha256"] == sum:
		return nil
	case err == nil:
		return domain.E(domain.CodeConflict, "%s is already archived with different content (sha256 %s, %d bytes)", name, meta["sha256"], size)
	case domain.CodeOf(err) != domain.CodeNotFound:
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return a.Obj.Put(ctx, key, f, n, map[string]string{"sha256": sum})
}

// FetchWAL writes the archived name to dest (restore_command "%f %p") after verifying it. A missing
// name returns domain.ErrNotFound, which PostgreSQL treats as the end of the archive.
func (a *Archive) FetchWAL(ctx context.Context, name, dest string) error {
	if !ValidWALName(name) {
		return domain.E(domain.CodeInvalidInput, "not a WAL file name: %q", name)
	}
	return a.fetchVerified(ctx, a.walKey(name), dest, MaxWALBytes)
}

func (a *Archive) fetchVerified(ctx context.Context, key, dest string, max int64) error {
	rc, meta, err := a.Obj.Get(ctx, key)
	if err != nil {
		return err
	}
	defer rc.Close()
	want := meta["sha256"]
	if want == "" {
		return fmt.Errorf("%w: %s has no recorded sha256", ErrIntegrity, key)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".fetch-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(rc, max+1))
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n > max {
		return domain.E(domain.CodeResourceLimit, "%s exceeds %d bytes", key, max)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%w: %s has sha256 %s, recorded %s", ErrIntegrity, key, got, want)
	}
	return os.Rename(tmp.Name(), dest)
}

// PushBase archives a base backup tar read from r (pg_basebackup -Ft -D - output) under label
// (generated from the time when empty) and returns the label and its SHA-256.
func (a *Archive) PushBase(ctx context.Context, r io.Reader, label string) (string, string, error) {
	if label == "" {
		label = "base-" + time.Now().UTC().Format("20060102T150405Z")
	}
	if !labelRe.MatchString(label) {
		return "", "", domain.E(domain.CodeInvalidInput, "invalid base backup label %q", label)
	}
	if err := os.MkdirAll(a.spoolDir(), 0o700); err != nil {
		return "", "", err
	}
	tmp, err := os.CreateTemp(a.spoolDir(), ".base-*")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, MaxBaseBytes+1))
	if err != nil {
		return "", "", err
	}
	if n > MaxBaseBytes {
		return "", "", domain.E(domain.CodeResourceLimit, "base backup exceeds %d bytes", int64(MaxBaseBytes))
	}
	if n == 0 {
		return "", "", domain.E(domain.CodeInvalidInput, "empty base backup")
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}
	if err := checkBaseTar(tmp); err != nil {
		return "", "", err
	}
	if _, _, err := a.Obj.Stat(ctx, a.baseKey(label)); err == nil {
		return "", "", domain.E(domain.CodeConflict, "base backup %s already exists", label)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}
	if err := a.Obj.Put(ctx, a.baseKey(label), tmp, n, map[string]string{"sha256": sum}); err != nil {
		return "", "", err
	}
	return label, sum, nil
}

// Bases lists base backup labels, oldest first (labels generated by PushBase sort by time).
func (a *Archive) Bases(ctx context.Context) ([]string, error) {
	keys, err := a.Obj.List(ctx, a.Prefix+"base/")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, k := range keys {
		l := strings.TrimSuffix(strings.TrimPrefix(k, a.Prefix+"base/"), ".tar")
		if strings.HasSuffix(k, ".tar") && labelRe.MatchString(l) {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out, nil
}

// FetchBase verifies the base backup label ("latest" = newest) into a local spool file and then
// copies it to w, so a corrupt backup never reaches tar.
func (a *Archive) FetchBase(ctx context.Context, label string, w io.Writer) (string, error) {
	if label == "latest" {
		bases, err := a.Bases(ctx)
		if err != nil {
			return "", err
		}
		if len(bases) == 0 {
			return "", domain.ErrNotFound
		}
		label = bases[len(bases)-1]
	}
	if !labelRe.MatchString(label) {
		return "", domain.E(domain.CodeInvalidInput, "invalid base backup label %q", label)
	}
	if err := os.MkdirAll(a.spoolDir(), 0o700); err != nil {
		return "", err
	}
	dest := filepath.Join(a.spoolDir(), "base-fetch-"+label)
	defer os.Remove(dest)
	if err := a.fetchVerified(ctx, a.baseKey(label), dest, MaxBaseBytes); err != nil {
		return "", err
	}
	f, err := os.Open(dest)
	if err != nil {
		return "", err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return label, err
}

// checkBaseTar reads the whole tar and requires the files every PostgreSQL data directory has, so a
// truncated or foreign stream (for example from a failed pg_basebackup) is never archived as a base.
func checkBaseTar(r io.Reader) error {
	tr := tar.NewReader(r)
	need := map[string]bool{"PG_VERSION": false, "global/pg_control": false}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return domain.Wrap(domain.CodeInvalidInput, err, "base backup is not a complete tar")
		}
		if _, ok := need[strings.TrimPrefix(h.Name, "./")]; ok {
			need[strings.TrimPrefix(h.Name, "./")] = true
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return domain.Wrap(domain.CodeInvalidInput, err, "base backup is not a complete tar")
		}
	}
	for name, ok := range need {
		if !ok {
			return domain.E(domain.CodeInvalidInput, "base backup has no %s: not a PostgreSQL data directory", name)
		}
	}
	return nil
}
