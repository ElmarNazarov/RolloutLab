package storage

import (
	"context"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// ObjectStore is the part of the S3 API the team profile needs: the S3 CAS (RL-NFR-20, Master
// §13/§17 "private S3-compatible CAS") and the metadata WAL archive (RL-NFR-11). Get and Stat
// return domain.ErrNotFound for a missing key. Metadata keys are lower case without the
// "x-amz-meta-" prefix.
type ObjectStore interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, meta map[string]string) error
	Get(ctx context.Context, key string) (io.ReadCloser, map[string]string, error)
	Stat(ctx context.Context, key string) (size int64, meta map[string]string, err error)
	Remove(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]string, error)
}

// S3Config configures an S3-compatible endpoint. It is read only from the server environment,
// never from a project or an imported bundle.
type S3Config struct {
	Endpoint     string // host[:port]
	Secure       bool   // https (default); an "http://" endpoint turns it off
	Region       string
	Bucket       string
	Prefix       string // key prefix inside the bucket, e.g. "cas/"
	AccessKey    string
	SecretKey    string
	CreateBucket bool // create the bucket when it is missing (single-tenant Compose profile)
}

// S3ConfigFromEnv reads <prefix>ENDPOINT, BUCKET, REGION, KEY_PREFIX, ACCESS_KEY[_FILE],
// SECRET_KEY[_FILE] and CREATE_BUCKET. ok is false when <prefix>ENDPOINT is unset. A partial
// configuration is an error, never a silent fall back to another backend.
func S3ConfigFromEnv(prefix string, getenv func(string) string) (cfg S3Config, ok bool, err error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	ep := strings.TrimSpace(getenv(prefix + "ENDPOINT"))
	if ep == "" {
		return S3Config{}, false, nil
	}
	cfg.Secure = true
	if strings.Contains(ep, "://") {
		u, perr := url.Parse(ep)
		if perr != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.User != nil || u.RawQuery != "" {
			return S3Config{}, true, domain.E(domain.CodeInvalidInput, "%sENDPOINT must be host[:port] or http(s)://host[:port], got %q", prefix, ep)
		}
		switch u.Scheme {
		case "https":
		case "http":
			cfg.Secure = false
		default:
			return S3Config{}, true, domain.E(domain.CodeInvalidInput, "%sENDPOINT scheme must be http or https", prefix)
		}
		ep = u.Host
	} else if strings.ContainsAny(ep, "/?@") {
		return S3Config{}, true, domain.E(domain.CodeInvalidInput, "%sENDPOINT must be host[:port] or http(s)://host[:port], got %q", prefix, ep)
	}
	cfg.Endpoint = ep
	cfg.Region = strings.TrimSpace(getenv(prefix + "REGION"))
	cfg.Bucket = strings.TrimSpace(getenv(prefix + "BUCKET"))
	cfg.Prefix = strings.TrimLeft(strings.TrimSpace(getenv(prefix+"KEY_PREFIX")), "/")
	if cfg.Prefix != "" && !strings.HasSuffix(cfg.Prefix, "/") {
		cfg.Prefix += "/"
	}
	cfg.CreateBucket = getenv(prefix+"CREATE_BUCKET") == "1"
	if cfg.AccessKey, err = secretFromEnv(prefix+"ACCESS_KEY", getenv); err != nil {
		return S3Config{}, true, err
	}
	if cfg.SecretKey, err = secretFromEnv(prefix+"SECRET_KEY", getenv); err != nil {
		return S3Config{}, true, err
	}
	switch {
	case cfg.Bucket == "":
		return S3Config{}, true, domain.E(domain.CodeInvalidInput, "%sBUCKET is required with %sENDPOINT", prefix, prefix)
	case cfg.AccessKey == "" || cfg.SecretKey == "":
		return S3Config{}, true, domain.E(domain.CodeInvalidInput, "%sACCESS_KEY(_FILE) and %sSECRET_KEY(_FILE) are required with %sENDPOINT", prefix, prefix, prefix)
	}
	return cfg, true, nil
}

// secretFromEnv prefers name_FILE (a mounted secret) over name; a named but unreadable file fails.
func secretFromEnv(name string, getenv func(string) string) (string, error) {
	if f := getenv(name + "_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", domain.Wrap(domain.CodeInternal, err, "%s_FILE %s cannot be read", name, f)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(getenv(name)), nil
}

// MemObjectStore is an in-memory ObjectStore for tests. Corrupt replaces stored bytes in place.
type MemObjectStore struct {
	mu   sync.Mutex
	objs map[string]memObject
	// Puts counts successful Put calls.
	Puts int
}

type memObject struct {
	data []byte
	meta map[string]string
}

func NewMemObjectStore() *MemObjectStore { return &MemObjectStore{objs: map[string]memObject{}} }

func (m *MemObjectStore) Put(_ context.Context, key string, r io.Reader, size int64, meta map[string]string) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if size >= 0 && int64(len(b)) != size {
		return domain.E(domain.CodeInvalidInput, "short object: %d of %d bytes", len(b), size)
	}
	mm := map[string]string{}
	for k, v := range meta {
		mm[strings.ToLower(k)] = v
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[key] = memObject{data: b, meta: mm}
	m.Puts++
	return nil
}

func (m *MemObjectStore) Get(_ context.Context, key string) (io.ReadCloser, map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok {
		return nil, nil, domain.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(string(o.data))), copyMeta(o.meta), nil
}

func (m *MemObjectStore) Stat(_ context.Context, key string) (int64, map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok {
		return 0, nil, domain.ErrNotFound
	}
	return int64(len(o.data)), copyMeta(o.meta), nil
}

func (m *MemObjectStore) Remove(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, key)
	return nil
}

func (m *MemObjectStore) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.objs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Corrupt overwrites the stored bytes of key, keeping its metadata (simulates bit rot or tampering).
func (m *MemObjectStore) Corrupt(key string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o := m.objs[key]
	o.data = data
	m.objs[key] = o
}

func copyMeta(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
