package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// MaxArtifactBytes caps a single artifact (evidence is streamed in bounded chunks upstream).
const MaxArtifactBytes = 256 << 20

// CAS is an immutable content-addressed blob store. Access control lives in artifact_refs
// metadata; the CAS itself never serves a blob without the caller resolving a project ref first.
type CAS interface {
	Put(ctx context.Context, r io.Reader) (digest string, size int64, err error)
	Get(ctx context.Context, digest string) (io.ReadCloser, error)
	Has(ctx context.Context, digest string) (bool, error)
	Delete(ctx context.Context, digest string) error
}

// ErrCorrupt marks a blob whose content no longer matches its digest.
var ErrCorrupt = errors.New("artifact corruption")

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidDigest checks "sha256:<64 hex>".
func ValidDigest(d string) bool { return digestRe.MatchString(d) }

// FSCAS stores blobs under root/sha256/<2>/<62>. Writes are atomic (temp + rename) and
// verified; existing blobs are never overwritten.
type FSCAS struct {
	root string
	mu   sync.Mutex
}

func NewFSCAS(root string) (*FSCAS, error) {
	if err := os.MkdirAll(filepath.Join(root, "sha256"), 0o700); err != nil {
		return nil, err
	}
	return &FSCAS{root: root}, nil
}

func (c *FSCAS) path(d string) (string, error) {
	if !ValidDigest(d) {
		return "", domain.E(domain.CodeInvalidInput, "invalid digest")
	}
	h := d[len("sha256:"):]
	return filepath.Join(c.root, "sha256", h[:2], h[2:]), nil
}

func (c *FSCAS) Put(_ context.Context, r io.Reader) (string, int64, error) {
	tmp, err := os.CreateTemp(c.root, ".put-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, MaxArtifactBytes+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, err
	}
	if n > MaxArtifactBytes {
		return "", 0, domain.E(domain.CodeResourceLimit, "artifact exceeds %d bytes", MaxArtifactBytes)
	}
	d := "sha256:" + hex.EncodeToString(h.Sum(nil))
	p, _ := c.path(d)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := os.Stat(p); err == nil {
		return d, n, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", 0, err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return "", 0, err
	}
	_ = os.Chmod(p, 0o400)
	return d, n, nil
}

// PutBytes is a convenience wrapper.
func PutBytes(ctx context.Context, c CAS, b []byte) (string, error) {
	d, _, err := c.Put(ctx, bytes.NewReader(b))
	return d, err
}

type verifyingReader struct {
	f    io.ReadCloser
	h    io.Writer
	sum  func() []byte
	want string
	done bool
}

func (v *verifyingReader) Read(p []byte) (int, error) {
	n, err := v.f.Read(p)
	if n > 0 {
		v.h.Write(p[:n])
	}
	if errors.Is(err, io.EOF) && !v.done {
		v.done = true
		if got := "sha256:" + hex.EncodeToString(v.sum()); got != v.want {
			return n, fmt.Errorf("%w: %s has digest %s", ErrCorrupt, v.want, got)
		}
	}
	return n, err
}

func (v *verifyingReader) Close() error { return v.f.Close() }

// Get returns a reader that fails at EOF if the blob no longer matches its digest.
func (c *FSCAS) Get(_ context.Context, d string) (io.ReadCloser, error) {
	p, err := c.path(d)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if os.IsNotExist(err) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	return &verifyingReader{f: f, h: h, sum: func() []byte { return h.Sum(nil) }, want: d}, nil
}

func (c *FSCAS) Has(_ context.Context, d string) (bool, error) {
	p, err := c.path(d)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

func (c *FSCAS) Delete(_ context.Context, d string) error {
	p, err := c.path(d)
	if err != nil {
		return err
	}
	_ = os.Chmod(p, 0o600)
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// ReadAll fetches and verifies a blob fully (bounded).
func ReadAll(ctx context.Context, c CAS, d string) ([]byte, error) {
	rc, err := c.Get(ctx, d)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, MaxArtifactBytes+1))
}
