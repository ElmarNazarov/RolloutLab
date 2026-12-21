package lab

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MemcachedPort is the client port of the lab's Memcached cache.
const MemcachedPort = 11211

// Memcached drives the lab's Memcached cache (RL-FR-17) over the text protocol from the worker. The
// image ships no client, so the lab dials the cache container (and only it, SD-05); keys are
// listed with "lru_crawler metadump all". Keys and values are sent as protocol tokens, never as
// shell text.
type Memcached struct {
	addr string
	dial func(ctx context.Context) (net.Conn, error)
}

// NewMemcached returns the driver of the lab's Memcached cache, or nil when the lab has none.
func NewMemcached(l *Lab) *Memcached {
	in := l.byEngine(EngineMemcached)
	if in == nil {
		return nil
	}
	return newMemcachedAt(net.JoinHostPort(in.Host, strconv.Itoa(MemcachedPort)))
}

func newMemcachedAt(addr string) *Memcached {
	d := &net.Dialer{Timeout: 5 * time.Second}
	return &Memcached{addr: addr, dial: func(ctx context.Context) (net.Conn, error) { return d.DialContext(ctx, "tcp", addr) }}
}

// Engine implements CacheEngine.
func (m *Memcached) Engine() string { return EngineMemcached }

// conn dials the cache, retrying for a few seconds: the container is ready once running, the
// listener may lag behind by a moment.
func (m *Memcached) conn(ctx context.Context) (net.Conn, *bufio.Reader, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := m.dial(ctx)
		if err == nil {
			_ = c.SetDeadline(time.Now().Add(30 * time.Second))
			return c, bufio.NewReader(c), nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, nil, fmt.Errorf("memcached %s: %w", m.addr, err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// validKey reports whether a key is a valid protocol token (no whitespace or control characters,
// at most 250 bytes).
func validKey(k string) bool {
	if k == "" || len(k) > 250 {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] <= ' ' || k[i] == 0x7f {
			return false
		}
	}
	return true
}

// Set stores a value without expiry.
func (m *Memcached) Set(ctx context.Context, key, value string) error {
	if !validKey(key) {
		return fmt.Errorf("memcached: invalid key %q", key)
	}
	c, r, err := m.conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	if _, err := fmt.Fprintf(c, "set %s 0 0 %d\r\n%s\r\n", key, len(value), value); err != nil {
		return err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	if strings.TrimSpace(line) != "STORED" {
		return fmt.Errorf("memcached set %s: %s", key, strings.TrimSpace(line))
	}
	return nil
}

// Get reads a value (ok false when absent).
func (m *Memcached) Get(ctx context.Context, key string) (string, bool, error) {
	if !validKey(key) {
		return "", false, fmt.Errorf("memcached: invalid key %q", key)
	}
	c, r, err := m.conn(ctx)
	if err != nil {
		return "", false, err
	}
	defer c.Close()
	if _, err := fmt.Fprintf(c, "get %s\r\n", key); err != nil {
		return "", false, err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return "", false, err
	}
	line = strings.TrimSpace(line)
	if line == "END" {
		return "", false, nil
	}
	f := strings.Fields(line)
	if len(f) < 4 || f[0] != "VALUE" {
		return "", false, fmt.Errorf("memcached get %s: %s", key, line)
	}
	n, err := strconv.Atoi(f[3])
	if err != nil || n < 0 || n > 1<<20 {
		return "", false, fmt.Errorf("memcached get %s: bad length %q", key, f[3])
	}
	buf := make([]byte, n+2)
	if _, err := readFull(r, buf); err != nil {
		return "", false, err
	}
	return string(buf[:n]), true, nil
}

func readFull(r *bufio.Reader, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		k, err := r.Read(buf[n:])
		n += k
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// keys lists every key with "lru_crawler metadump all" (keys are URL-encoded in the dump).
func (m *Memcached) keys(ctx context.Context) ([]string, error) {
	c, r, err := m.conn(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if _, err := fmt.Fprint(c, "lru_crawler metadump all\r\n"); err != nil {
		return nil, err
	}
	var out []string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		switch {
		case line == "END":
			return out, nil
		case strings.HasPrefix(line, "ERROR"), strings.HasPrefix(line, "CLIENT_ERROR"), strings.HasPrefix(line, "SERVER_ERROR"), strings.HasPrefix(line, "BUSY"):
			return nil, fmt.Errorf("memcached metadump: %s", line)
		case strings.HasPrefix(line, "key="):
			raw, _, _ := strings.Cut(strings.TrimPrefix(line, "key="), " ")
			k, err := url.QueryUnescape(raw)
			if err != nil {
				k = raw
			}
			out = append(out, k)
		}
	}
}

// InvalidateMatching implements CacheEngine.
func (m *Memcached) InvalidateMatching(ctx context.Context, matches []KeyMatch) (int, error) {
	all, err := m.keys(ctx)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, k := range all {
		hit := false
		for _, mt := range matches {
			if mt.Match(k) {
				hit = true
				break
			}
		}
		if !hit || !validKey(k) {
			continue
		}
		ok, err := m.delete(ctx, k)
		if err != nil {
			return deleted, err
		}
		if ok {
			deleted++
		}
	}
	return deleted, nil
}

func (m *Memcached) delete(ctx context.Context, key string) (bool, error) {
	c, r, err := m.conn(ctx)
	if err != nil {
		return false, err
	}
	defer c.Close()
	if _, err := fmt.Fprintf(c, "delete %s\r\n", key); err != nil {
		return false, err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(line) {
	case "DELETED":
		return true, nil
	case "NOT_FOUND":
		return false, nil
	}
	return false, fmt.Errorf("memcached delete %s: %s", key, strings.TrimSpace(line))
}
