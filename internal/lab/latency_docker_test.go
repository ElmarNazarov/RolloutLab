package lab

import (
	"context"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// sslRoundTrip opens a new connection to addr, sends a PostgreSQL SSLRequest and waits for the
// one-byte answer: one request chunk and one response chunk through the proxy.
func sslRoundTrip(t *testing.T, addr string) time.Duration {
	t.Helper()
	start := time.Now()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := c.Write([]byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f}); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1)
	if _, err := io.ReadFull(c, b); err != nil {
		t.Fatalf("ssl answer: %v", err)
	}
	return time.Since(start)
}

// aliasRoundTrip times pg_isready against the database's alias from inside the lab (fixed argv; the
// host is a positional parameter, never interpolated). It returns the exit code and milliseconds.
func aliasRoundTrip(t *testing.T, ctx context.Context, rt *DockerRuntime, l *Lab, in *Instance, host string) (int, int) {
	t.Helper()
	script := `s=$(date +%s%N); pg_isready -q -h "$0" -p 5432 -t 15; r=$?; e=$(date +%s%N); echo "$r $(( (e - s) / 1000000 ))"`
	r, err := rt.Exec(ctx, l, in, []string{"bash", "-c", script, host}, nil)
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("alias probe: %v %+v", err, r)
	}
	f := strings.Fields(string(r.Stdout))
	if len(f) != 2 {
		t.Fatalf("alias probe output %q", r.Stdout)
	}
	code, _ := strconv.Atoi(f[0])
	ms, _ := strconv.Atoi(f[1])
	return code, ms
}

// RL-FR-19, RL-FR-11, RL-T-18: on a real lab the database starts behind the lab-owned delay proxy
// (hardened: read-only rootfs, no published ports, no mounts); outside a fault window the proxy adds
// nothing; a latency set by exec delays both directions for the worker and for peers reaching the
// database by its alias, jitter stays within its bound, removing the latency restores the round
// trip, and a partition cuts the proxied database until it heals. Requires ROLLOUTLAB_TEST_DOCKER=1,
// a Docker socket, running inside a container, and ROLLOUTLAB_LABPROXY naming a Linux build of
// cmd/labproxy.
func TestDockerDelayProxyLatency(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run")
	}
	rt, err := NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if rt.Self == "" {
		t.Skip("must run inside a container attached to lab networks")
	}
	if rt.ProxyBinary == "" {
		t.Skip("set " + ProxyBinaryEnv + " to a Linux build of cmd/labproxy")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	img, err := rt.C.ImageInspect(ctx, "postgres:17.6-bookworm")
	if err != nil {
		t.Skip("postgres image not present: ", err)
	}
	m := Manifest{APIVersion: ManifestVersion, LabID: UniqueLabID("lab-latency"), Project: "test", LeaseSeconds: 300}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: DBHost, Image: img.ID, Role: "database", Port: 5432, MemoryMB: 1024, LatencyProxy: true,
		Env: map[string]string{"POSTGRES_USER": DBUser, "POSTGRES_PASSWORD": LabSecretValue, "POSTGRES_DB": DBName}}}
	l, err := rt.Up(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Down(context.Background(), l) })
	if l.ProxyUnavailable != "" {
		t.Fatalf("proxy unavailable: %s", l.ProxyUnavailable)
	}
	db := l.ByRole("database")
	if db == nil || db.Proxy == nil {
		t.Fatalf("database not behind a proxy: %+v", db)
	}
	ci, err := rt.C.ContainerInspect(ctx, db.Proxy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ci.HostConfig.ReadonlyRootfs || ci.HostConfig.PublishAllPorts || len(ci.HostConfig.PortBindings) != 0 || len(ci.Mounts) > 1 {
		t.Fatalf("proxy container not hardened: %+v", ci.HostConfig)
	}
	for _, mt := range ci.Mounts {
		if mt.Type != "tmpfs" {
			t.Fatalf("proxy mount %+v", mt)
		}
	}
	addr := net.JoinHostPort(db.Proxy.Host, "5432")
	// Postgres may still be starting: wait until it answers through the proxy.
	deadline := time.Now().Add(60 * time.Second)
	for {
		if code, _ := aliasRoundTrip(t, ctx, rt, l, db, DBHost); code == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("database not ready through its alias")
		}
		time.Sleep(500 * time.Millisecond)
	}
	base := sslRoundTrip(t, addr)
	if base > 250*time.Millisecond {
		t.Fatalf("proxy adds latency outside a fault window: %s", base)
	}

	if err := rt.SetLatency(ctx, l, db, 300, 0); err != nil {
		t.Fatal(err)
	}
	if d := sslRoundTrip(t, addr); d < 600*time.Millisecond || d > 3*time.Second {
		t.Fatalf("300 ms per direction: round trip %s", d)
	}
	if code, ms := aliasRoundTrip(t, ctx, rt, l, db, DBHost); code != 0 || ms < 600 {
		t.Fatalf("peers by alias must see the latency: exit %d after %d ms", code, ms)
	}

	if err := rt.SetLatency(ctx, l, db, 100, 100); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if d := sslRoundTrip(t, addr); d < 200*time.Millisecond || d > 1500*time.Millisecond {
			t.Fatalf("100 ms + jitter 100 ms per direction: round trip %s", d)
		}
	}

	if err := rt.SetLatency(ctx, l, db, 0, 0); err != nil {
		t.Fatal(err)
	}
	if d := sslRoundTrip(t, addr); d > 250*time.Millisecond {
		t.Fatalf("latency not removed: round trip %s", d)
	}

	if err := rt.Partition(ctx, l, db); err != nil {
		t.Fatal(err)
	}
	if c, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		_, _ = c.Write([]byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f})
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Fatal("partitioned database still answers through its proxy")
		}
		c.Close()
	}
	if err := rt.Heal(ctx, l, db); err != nil {
		t.Fatal(err)
	}
	if code, _ := aliasRoundTrip(t, ctx, rt, l, db, DBHost); code != 0 {
		t.Fatal("healed database not reachable by its alias")
	}
}
