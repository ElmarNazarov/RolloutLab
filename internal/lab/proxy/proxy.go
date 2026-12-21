// Package proxy is the lab delay proxy (RL-FR-19): a TCP forwarder the lab puts in front of a fault
// target so peers reach the target through it. Outside a fault window it forwards unchanged; during
// the window every chunk is delayed per direction by the declared latency plus optional jitter. It
// needs no capability: latency is added in user space, not by tc/netem (ADR 0007). The latency is
// read from a state file the lab writes by exec'ing this binary; there is no control port.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MaxMs bounds latency and jitter (same bound as the workload schema).
const MaxMs = 60000

// StatePath is where the proxy container keeps its current latency (a tmpfs).
const StatePath = "/run/labproxy/latency"

// Latency is the delay added per direction: Ms plus a uniform random value in [0, JitterMs].
type Latency struct {
	Ms       int
	JitterMs int
}

// FormatState renders a latency as state file content.
func FormatState(l Latency) []byte { return []byte(fmt.Sprintf("%d %d\n", l.Ms, l.JitterMs)) }

// ParseState parses state file content: two integers in [0, MaxMs].
func ParseState(b []byte) (Latency, error) {
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return Latency{}, errors.New("state: want \"<latencyMs> <jitterMs>\"")
	}
	var v [2]int
	for i, s := range f {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > MaxMs {
			return Latency{}, fmt.Errorf("state: %q is not a number of milliseconds in [0, %d]", s, MaxMs)
		}
		v[i] = n
	}
	return Latency{Ms: v[0], JitterMs: v[1]}, nil
}

// WriteState replaces the state file atomically (temporary file and rename).
func WriteState(path string, l Latency) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, FormatState(l), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Route is one forwarded port: Listen (":port") to Upstream ("host:port").
type Route struct {
	Listen   string
	Upstream string
}

// ParseRoute parses "<port>=<host>:<port>".
func ParseRoute(s string) (Route, error) {
	lp, up, ok := strings.Cut(s, "=")
	if !ok {
		return Route{}, fmt.Errorf("route %q: want <port>=<host>:<port>", s)
	}
	if !validPort(lp) {
		return Route{}, fmt.Errorf("route %q: invalid listen port", s)
	}
	host, port, err := net.SplitHostPort(up)
	if err != nil || host == "" || !validPort(port) || strings.ContainsAny(host, " \t/@") {
		return Route{}, fmt.Errorf("route %q: invalid upstream", s)
	}
	return Route{Listen: ":" + lp, Upstream: up}, nil
}

func validPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == s
}

// Proxy forwards connections with the current latency.
type Proxy struct {
	lat atomic.Pointer[Latency]
	mu  sync.Mutex
	rnd *rand.Rand
	// DialTimeout bounds the connection to the upstream.
	DialTimeout time.Duration
}

// New returns a proxy with zero latency; seed drives the jitter.
func New(seed int64) *Proxy {
	p := &Proxy{rnd: rand.New(rand.NewSource(seed)), DialTimeout: 5 * time.Second}
	p.lat.Store(&Latency{})
	return p
}

// Set changes the latency; it applies to the next chunk of every connection.
func (p *Proxy) Set(l Latency) { p.lat.Store(&l) }

// Current returns the latency in force.
func (p *Proxy) Current() Latency { return *p.lat.Load() }

// delay draws the delay of one chunk.
func (p *Proxy) delay() time.Duration {
	l := p.Current()
	ms := l.Ms
	if l.JitterMs > 0 {
		p.mu.Lock()
		ms += p.rnd.Intn(l.JitterMs + 1)
		p.mu.Unlock()
	}
	return time.Duration(ms) * time.Millisecond
}

// Watch polls the state file and applies every valid latency it finds; invalid content keeps the
// last valid latency.
func (p *Proxy) Watch(ctx context.Context, path string, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if b, err := os.ReadFile(path); err == nil {
			if l, err := ParseState(b); err == nil && l != p.Current() {
				p.Set(l)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Serve accepts connections on ln and forwards each to upstream, resolved per connection.
func (p *Proxy) Serve(ctx context.Context, ln net.Listener, upstream string) error {
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		go p.handle(ctx, c, upstream)
	}
}

func (p *Proxy) handle(ctx context.Context, c net.Conn, upstream string) {
	defer c.Close()
	d := net.Dialer{Timeout: p.DialTimeout}
	up, err := d.DialContext(ctx, "tcp", upstream)
	if err != nil {
		return
	}
	defer up.Close()
	done := make(chan struct{})
	go func() {
		p.pipe(up, c)
		close(done)
	}()
	p.pipe(c, up)
	<-done
}

type chunk struct {
	b   []byte
	due time.Time
}

// pipe copies src to dst, holding every chunk until its due time; due times never decrease, so a
// stream is never reordered. EOF on src half-closes dst once every chunk was written.
func (p *Proxy) pipe(dst, src net.Conn) {
	q := make(chan chunk, 64)
	go func() {
		defer close(q)
		var last time.Time
		for {
			buf := make([]byte, 32<<10)
			n, err := src.Read(buf)
			if n > 0 {
				due := time.Now().Add(p.delay())
				if due.Before(last) {
					due = last
				}
				last = due
				q <- chunk{buf[:n], due}
			}
			if err != nil {
				return
			}
		}
	}()
	for c := range q {
		if w := time.Until(c.due); w > 0 {
			time.Sleep(w)
		}
		if _, err := dst.Write(c.b); err != nil {
			src.Close() // unblocks the reader
			for range q {
			}
			return
		}
	}
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		_ = dst.Close()
	}
}
