package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// S3CAS is the team-profile content-addressed store on an S3-compatible service (RL-NFR-20,
// Master §13/§17). Objects live at <prefix>sha256/<2>/<62> with the hex digest in the
// "sha256" metadata; every read is verified against the content address, so bit rot or a
// tampered object fails with "artifact corruption" instead of being served.
type S3CAS struct {
	obj    ObjectStore
	prefix string
	spool  string // local directory for staging uploads (digest first, then upload)
	max    int64
}

// NewS3CAS returns a CAS on obj; spool is a private local directory for staging uploads.
func NewS3CAS(obj ObjectStore, prefix, spool string) *S3CAS {
	return &S3CAS{obj: obj, prefix: prefix, spool: spool, max: MaxArtifactBytes}
}

func (c *S3CAS) key(d string) string {
	h := d[len("sha256:"):]
	return c.prefix + "sha256/" + h[:2] + "/" + h[2:]
}

func (c *S3CAS) Put(ctx context.Context, r io.Reader) (string, int64, error) {
	if err := os.MkdirAll(c.spool, 0o700); err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(c.spool, ".s3put-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, c.max+1))
	if err != nil {
		return "", 0, err
	}
	if n > c.max {
		return "", 0, domain.E(domain.CodeResourceLimit, "artifact exceeds %d bytes", c.max)
	}
	hexsum := hex.EncodeToString(h.Sum(nil))
	d := "sha256:" + hexsum
	key := c.key(d)
	// Content addressing makes concurrent identical uploads harmless; an existing object of the
	// right size is kept (its bytes are verified on every read), a wrong-sized one is replaced.
	if size, _, err := c.obj.Stat(ctx, key); err == nil && size == n {
		return d, n, nil
	} else if err != nil && domain.CodeOf(err) != domain.CodeNotFound {
		return "", 0, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	if err := c.obj.Put(ctx, key, tmp, n, map[string]string{"sha256": hexsum}); err != nil {
		return "", 0, domain.Wrap(domain.CodeInternal, err, "s3 put %s", d)
	}
	return d, n, nil
}

func (c *S3CAS) Get(ctx context.Context, d string) (io.ReadCloser, error) {
	if !ValidDigest(d) {
		return nil, domain.E(domain.CodeInvalidInput, "invalid digest")
	}
	rc, meta, err := c.obj.Get(ctx, c.key(d))
	if err != nil {
		return nil, err
	}
	if got := meta["sha256"]; got != "" && "sha256:"+got != d {
		_ = rc.Close()
		return nil, fmt.Errorf("%w: %s is recorded as sha256:%s", errDigestMismatch, d, got)
	}
	h := sha256.New()
	return &verifyingReader{f: rc, h: h, sum: func() []byte { return h.Sum(nil) }, want: d}, nil
}

func (c *S3CAS) Has(ctx context.Context, d string) (bool, error) {
	if !ValidDigest(d) {
		return false, domain.E(domain.CodeInvalidInput, "invalid digest")
	}
	_, _, err := c.obj.Stat(ctx, c.key(d))
	switch {
	case err == nil:
		return true, nil
	case domain.CodeOf(err) == domain.CodeNotFound:
		return false, nil
	default:
		return false, err
	}
}

func (c *S3CAS) Delete(ctx context.Context, d string) error {
	if !ValidDigest(d) {
		return domain.E(domain.CodeInvalidInput, "invalid digest")
	}
	return c.obj.Remove(ctx, c.key(d))
}

var _ CAS = (*S3CAS)(nil)
