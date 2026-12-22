package storage

import (
	"context"
	"io"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// s3PartSize bounds the multipart buffer of uploads whose size is unknown.
const s3PartSize = 16 << 20

// S3ObjectStore talks to an S3-compatible service (AWS S3, MinIO) with minio-go (RL-NFR-20).
type S3ObjectStore struct {
	c      *minio.Client
	bucket string
}

// NewS3ObjectStore connects and checks the bucket; a missing bucket is created only with
// CreateBucket, otherwise start-up fails rather than writing evidence somewhere unexpected.
func NewS3ObjectStore(ctx context.Context, cfg S3Config) (*S3ObjectStore, error) {
	c, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: cfg.Secure,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "s3 endpoint %s", cfg.Endpoint)
	}
	ok, err := c.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "s3 bucket %s at %s", cfg.Bucket, cfg.Endpoint)
	}
	if !ok {
		if !cfg.CreateBucket {
			return nil, domain.E(domain.CodeInternal, "s3 bucket %s does not exist at %s", cfg.Bucket, cfg.Endpoint)
		}
		if err := c.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{Region: cfg.Region}); err != nil {
			if code := minio.ToErrorResponse(err).Code; code != "BucketAlreadyOwnedByYou" && code != "BucketAlreadyExists" {
				return nil, domain.Wrap(domain.CodeInternal, err, "create s3 bucket %s", cfg.Bucket)
			}
		}
	}
	return &S3ObjectStore{c: c, bucket: cfg.Bucket}, nil
}

func s3NotFound(err error) bool {
	code := minio.ToErrorResponse(err).Code
	return code == "NoSuchKey" || code == "NotFound"
}

func normMeta(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		k = strings.ToLower(k)
		out[strings.TrimPrefix(k, "x-amz-meta-")] = v
	}
	return out
}

func (s *S3ObjectStore) Put(ctx context.Context, key string, r io.Reader, size int64, meta map[string]string) error {
	_, err := s.c.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{
		UserMetadata: meta, ContentType: "application/octet-stream", PartSize: s3PartSize,
	})
	return err
}

func (s *S3ObjectStore) Get(ctx context.Context, key string) (io.ReadCloser, map[string]string, error) {
	o, err := s.c.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		if s3NotFound(err) {
			return nil, nil, domain.ErrNotFound
		}
		return nil, nil, err
	}
	st, err := o.Stat()
	if err != nil {
		_ = o.Close()
		if s3NotFound(err) {
			return nil, nil, domain.ErrNotFound
		}
		return nil, nil, err
	}
	return o, normMeta(st.UserMetadata), nil
}

func (s *S3ObjectStore) Stat(ctx context.Context, key string) (int64, map[string]string, error) {
	st, err := s.c.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if s3NotFound(err) {
			return 0, nil, domain.ErrNotFound
		}
		return 0, nil, err
	}
	return st.Size, normMeta(st.UserMetadata), nil
}

func (s *S3ObjectStore) Remove(ctx context.Context, key string) error {
	err := s.c.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
	if err != nil && s3NotFound(err) {
		return nil
	}
	return err
}

func (s *S3ObjectStore) List(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	for o := range s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, o.Err
		}
		out = append(out, o.Key)
	}
	return out, nil
}

// WaitS3ObjectStore retries NewS3ObjectStore until it succeeds or wait elapses (a server that is
// still starting, as in the Docker-level tests).
func WaitS3ObjectStore(ctx context.Context, cfg S3Config, wait time.Duration) (*S3ObjectStore, error) {
	deadline := time.Now().Add(wait)
	for {
		s, err := NewS3ObjectStore(ctx, cfg)
		if err == nil || time.Now().After(deadline) {
			return s, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

var _ ObjectStore = (*S3ObjectStore)(nil)

// errDigestMismatch marks a blob whose bytes no longer match its content address. It is
// ErrCorrupt so the artifact-integrity metric counts S3 and file CAS corruption alike (RL-NFR-08).
var errDigestMismatch = ErrCorrupt
