package proxy

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// echoServer accepts connections and echoes everything back until the peer half-closes.
func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

// startProxy serves p on a loopback listener in front of upstream and returns its address.
func startProxy(t *testing.T, p *Proxy, upstream string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = p.Serve(ctx, ln, upstream) }()
	return ln.Addr().String()
}

func rtt(t *testing.T, c net.Conn, msg string) time.Duration {
	t.Helper()
	start := time.Now()
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(msg))
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != msg {
		t.Fatalf("echo %q, want %q", buf, msg)
	}
	return time.Since(start)
}

// RL-FR-19: the declared latency is added once per direction, so a request/response round trip
// through the proxy takes at least twice the latency.
func TestDelayPerDirection(t *testing.T) {
	p := New(1)
	p.Set(Latency{Ms: 100})
	c, err := net.Dial("tcp", startProxy(t, p, echoServer(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if d := rtt(t, c, "ping"); d < 200*time.Millisecond || d > 3*time.Second {
		t.Fatalf("round trip %s, want >= 200ms (100ms per direction)", d)
	}
}

// RL-FR-19: outside a fault window the proxy forwards unchanged (data, order, half-close).
func TestZeroLatencyPassthrough(t *testing.T) {
	p := New(1)
	c, err := net.Dial("tcp", startProxy(t, p, echoServer(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	go func() {
		_, _ = c.Write(payload)
		_ = c.(*net.TCPConn).CloseWrite()
	}()
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("passthrough changed the stream: %d of %d bytes", len(got), len(payload))
	}
	if d := rtt2(t, p); d > 150*time.Millisecond {
		t.Fatalf("zero latency round trip %s", d)
	}
}

func rtt2(t *testing.T, p *Proxy) time.Duration {
	c, err := net.Dial("tcp", startProxy(t, p, echoServer(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return rtt(t, c, "x")
}

// RL-FR-19: jitter adds U[0, jitterMs] to the latency and never reorders a stream.
func TestJitterBoundsAndOrder(t *testing.T) {
	p := New(7)
	p.Set(Latency{Ms: 20, JitterMs: 30})
	seen := map[time.Duration]bool{}
	for i := 0; i < 2000; i++ {
		d := p.delay()
		if d < 20*time.Millisecond || d > 50*time.Millisecond {
			t.Fatalf("delay %s outside [20ms, 50ms]", d)
		}
		seen[d] = true
	}
	if len(seen) < 10 {
		t.Fatalf("jitter is not random: %d distinct delays", len(seen))
	}
	p.Set(Latency{Ms: 5})
	for i := 0; i < 100; i++ {
		if d := p.delay(); d != 5*time.Millisecond {
			t.Fatalf("no jitter declared but delay %s", d)
		}
	}
	p.Set(Latency{Ms: 1, JitterMs: 15})
	c, err := net.Dial("tcp", startProxy(t, p, echoServer(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var want bytes.Buffer
	for i := 0; i < 50; i++ {
		msg := []byte{byte('a' + i%26)}
		want.Write(msg)
		if _, err := c.Write(msg); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	got := make([]byte, want.Len())
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("stream reordered: %q want %q", got, want.Bytes())
	}
}

// RL-FR-19: the latency written to the state file reaches connections that are already open and is
// removed again when the window ends.
func TestLatencyChangeAppliesToOpenConnection(t *testing.T) {
	state := filepath.Join(t.TempDir(), "latency")
	if err := WriteState(state, Latency{}); err != nil {
		t.Fatal(err)
	}
	p := New(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Watch(ctx, state, 10*time.Millisecond)
	c, err := net.Dial("tcp", startProxy(t, p, echoServer(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if d := rtt(t, c, "a"); d > 150*time.Millisecond {
		t.Fatalf("before the window: %s", d)
	}
	if err := WriteState(state, Latency{Ms: 150}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return p.Current().Ms == 150 })
	if d := rtt(t, c, "b"); d < 300*time.Millisecond {
		t.Fatalf("during the window: %s, want >= 300ms", d)
	}
	if err := WriteState(state, Latency{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return p.Current().Ms == 0 })
	if d := rtt(t, c, "c"); d > 150*time.Millisecond {
		t.Fatalf("after the window: %s", d)
	}
	// A broken state file keeps the last valid latency (never a silent change).
	if err := os.WriteFile(state, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if p.Current() != (Latency{}) {
		t.Fatalf("garbage state changed latency to %+v", p.Current())
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// RL-FR-19, RL-FR-11: the state file and routes accept only bounded numbers and host:port upstreams.
func TestStateParse(t *testing.T) {
	for in, want := range map[string]Latency{"0 0\n": {}, "200 50\n": {Ms: 200, JitterMs: 50}, "60000 60000": {Ms: 60000, JitterMs: 60000}} {
		got, err := ParseState([]byte(in))
		if err != nil || got != want {
			t.Fatalf("ParseState(%q) = %+v, %v", in, got, err)
		}
		back, err := ParseState(FormatState(got))
		if err != nil || back != got {
			t.Fatalf("round trip %+v: %+v %v", got, back, err)
		}
	}
	for _, in := range []string{"", "abc", "-1 0", "1 -1", "60001 0", "0 60001", "1 2 3 4", "1 2 -3", "1 2 03", "1"} {
		if _, err := ParseState([]byte(in)); err == nil {
			t.Fatalf("ParseState(%q) accepted", in)
		}
	}
	r, err := ParseRoute("5432=rl-lab-postgres:5432")
	if err != nil || r.Listen != ":5432" || r.Upstream != "rl-lab-postgres:5432" {
		t.Fatalf("route %+v %v", r, err)
	}
	for _, in := range []string{"", "5432", "0=a:1", "70000=a:1", "5432=a", "5432=:1", "5432=a:0", "x=a:1", "5432=a b:1"} {
		if _, err := ParseRoute(in); err == nil {
			t.Fatalf("ParseRoute(%q) accepted", in)
		}
	}
}

// RL-FR-19: setting a latency returns only once the serving proxy has applied it (it acknowledges
// the state's generation), so traffic right after the set already carries the latency; a proxy that
// never applies it makes the set fail instead of reporting a latency that is not in force.
func TestSetWaitsForProxy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latency")
	if err := WriteState(path, Latency{}); err != nil {
		t.Fatal(err)
	}
	if err := SetAndWait(path, Latency{Ms: 300}, 300*time.Millisecond); err == nil {
		t.Fatal("set without a serving proxy must fail")
	}
	p := New(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Watch(ctx, path, 150*time.Millisecond)
	for _, l := range []Latency{{Ms: 300}, {Ms: 300, JitterMs: 20}, {}} {
		if err := SetAndWait(path, l, 3*time.Second); err != nil {
			t.Fatal(err)
		}
		if got := p.Current(); got != l {
			t.Fatalf("set returned before the proxy applied %+v: current %+v", l, got)
		}
	}
	if l, err := ParseState([]byte("250 10 1734800000000000001\n")); err != nil || l != (Latency{Ms: 250, JitterMs: 10}) {
		t.Fatalf("state with generation: %+v %v", l, err)
	}
	if _, err := ParseState([]byte("250 10 x\n")); err == nil {
		t.Fatal("non-numeric generation accepted")
	}
}

// readWithin reads len(want) bytes from c within d; ok is false when nothing complete arrived.
func readWithin(c net.Conn, n int, d time.Duration) (string, bool) {
	buf := make([]byte, n)
	_ = c.SetReadDeadline(time.Now().Add(d))
	defer c.SetReadDeadline(time.Time{})
	if _, err := io.ReadFull(c, buf); err != nil {
		return "", false
	}
	return string(buf), true
}

// RL-FR-19, RL-FR-35: in mode stall the proxy holds every forwarded chunk, in both directions and on
// new connections too, until the mode returns to forward; then the held bytes are delivered in
// order and nothing is lost.
func TestStallHoldsAllForwardedTraffic(t *testing.T) {
	p := New(1)
	addr := startProxy(t, p, echoServer(t))
	open, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if d := rtt(t, open, "warm"); d > 2*time.Second {
		t.Fatalf("forward mode round trip %s", d)
	}
	p.SetMode(ModeStall)
	if p.Mode() != ModeStall {
		t.Fatalf("mode %q", p.Mode())
	}
	if _, err := open.Write([]byte("held")); err != nil {
		t.Fatal(err)
	}
	if got, ok := readWithin(open, 4, 300*time.Millisecond); ok {
		t.Fatalf("open connection answered %q during the stall", got)
	}
	fresh, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if _, err := fresh.Write([]byte("new!")); err != nil {
		t.Fatal(err)
	}
	if got, ok := readWithin(fresh, 4, 300*time.Millisecond); ok {
		t.Fatalf("new connection answered %q during the stall", got)
	}
	p.SetMode(ModeForward)
	if got, ok := readWithin(open, 4, 5*time.Second); !ok || got != "held" {
		t.Fatalf("held bytes after release: %q %v", got, ok)
	}
	if got, ok := readWithin(fresh, 4, 5*time.Second); !ok || got != "new!" {
		t.Fatalf("new connection after release: %q %v", got, ok)
	}
	// A second stall after a release holds again; an unknown mode changes nothing.
	p.SetMode(ModeStall)
	p.SetMode("pause")
	if p.Mode() != ModeStall {
		t.Fatalf("unknown mode changed the proxy: %q", p.Mode())
	}
	if _, err := open.Write([]byte("two!")); err != nil {
		t.Fatal(err)
	}
	if got, ok := readWithin(open, 4, 300*time.Millisecond); ok {
		t.Fatalf("second stall answered %q", got)
	}
	p.SetMode(ModeForward)
	if got, ok := readWithin(open, 4, 5*time.Second); !ok || got != "two!" {
		t.Fatalf("after second release: %q %v", got, ok)
	}
}

// RL-FR-19: mode state is "forward" or "stall" with an optional numeric generation; anything else
// is refused and keeps the mode in force.
func TestModeStateParse(t *testing.T) {
	for in, want := range map[string]string{"forward\n": ModeForward, "stall": ModeStall, "stall 17\n": ModeStall, " forward 3 ": ModeForward} {
		got, err := ParseMode([]byte(in))
		if err != nil || got != want {
			t.Fatalf("ParseMode(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "pause", "stall x", "stall 1 2", "STALL", "forward -1"} {
		if _, err := ParseMode([]byte(in)); err == nil {
			t.Fatalf("ParseMode(%q) accepted", in)
		}
	}
	if string(FormatMode(ModeStall)) != "stall\n" {
		t.Fatalf("format %q", FormatMode(ModeStall))
	}
	p := New(1)
	path := filepath.Join(t.TempDir(), "mode")
	if err := os.WriteFile(path, []byte("pause\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.WatchMode(ctx, path, 5*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	if p.Mode() != ModeForward {
		t.Fatalf("invalid state changed the mode: %q", p.Mode())
	}
	if _, err := os.Stat(AppliedPath(path)); err == nil {
		t.Fatal("invalid state was acknowledged")
	}
}

// RL-FR-19: SetModeAndWait returns only once the serving proxy applied the mode, and fails when no
// proxy acknowledges it (a stall is never reported as injected when it is not).
func TestSetModeWaitsForProxy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mode")
	if err := SetModeAndWait(path, ModeStall, 100*time.Millisecond); err == nil {
		t.Fatal("no proxy acknowledged the stall, yet SetModeAndWait succeeded")
	}
	p := New(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.WatchMode(ctx, path, 5*time.Millisecond)
	if err := SetModeAndWait(path, ModeStall, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if p.Mode() != ModeStall {
		t.Fatalf("mode %q after SetModeAndWait", p.Mode())
	}
	if err := SetModeAndWait(path, ModeForward, 5*time.Second); err != nil || p.Mode() != ModeForward {
		t.Fatalf("release: %v %q", err, p.Mode())
	}
	if err := SetModeAndWait(path, "pause", time.Second); err == nil {
		t.Fatal("unknown mode accepted")
	}
}
