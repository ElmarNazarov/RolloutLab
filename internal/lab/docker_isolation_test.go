package lab

import (
	"context"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func dockerLab(t *testing.T, ctx context.Context, rt *DockerRuntime, id string) *Lab {
	t.Helper()
	return dockerLabLease(t, ctx, rt, id, 60)
}

func dockerLabLease(t *testing.T, ctx context.Context, rt *DockerRuntime, id string, leaseSeconds int) *Lab {
	t.Helper()
	l, err := upDBLab(t, ctx, rt, id, leaseSeconds)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Down(context.Background(), l) })
	return l
}

// upDBLab brings up a one-database lab and returns Up's error.
func upDBLab(t *testing.T, ctx context.Context, rt *DockerRuntime, id string, leaseSeconds int) (*Lab, error) {
	t.Helper()
	img, err := rt.C.ImageInspect(ctx, "postgres:17.6-bookworm")
	if err != nil {
		t.Skip("postgres image not present: ", err)
	}
	m := Manifest{APIVersion: ManifestVersion, LabID: id, Project: "test", LeaseSeconds: leaseSeconds}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: DBHost, Image: img.ID, Role: "database", Port: 5432, MemoryMB: 1024,
		Env: map[string]string{"POSTGRES_USER": DBUser, "POSTGRES_PASSWORD": LabSecretValue, "POSTGRES_DB": DBName}}}
	return rt.Up(ctx, m)
}

// tcpProbe tries a TCP connection from inside a lab container (fixed argv; the address is passed
// as positional parameters, never interpolated into the script). It reports whether it connected.
func tcpProbe(t *testing.T, ctx context.Context, rt *DockerRuntime, l *Lab, in *Instance, host string, port int) bool {
	t.Helper()
	r, err := rt.Exec(ctx, l, in, []string{"timeout", "5", "bash", "-c", `exec 3<>"/dev/tcp/$0/$1"`, host, strconv.Itoa(port)}, nil)
	if err != nil {
		t.Fatalf("probe %s:%d: %v", host, port, err)
	}
	return r.ExitCode == 0
}

// RL-FR-11, RL-NFR-12, RL-T-10: a lab guest can reach neither the control-plane listener of the
// worker process that drives it nor anything outside the lab (no egress, no published ports).
// Requires ROLLOUTLAB_TEST_DOCKER=1, a Docker socket and running inside a container (the worker
// attaches itself to lab networks exactly as in the compose profile).
func TestDockerLabIsolation(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run")
	}
	rt, err := NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if rt.Self == "" {
		t.Skip("must run inside a container (the worker joins lab networks)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// What `serve --worker --listen 0.0.0.0:<port>` does at start-up, before any lab exists.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	addrs, err := ControlListenAddrs(ctx, rt.C, "0.0.0.0:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("api")) }), ReadHeaderTimeout: time.Second}
	defer srv.Close()
	var controlIP string
	for _, a := range addrs {
		ln, err := net.Listen("tcp", a)
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = srv.Serve(ln) }()
		if h := hostOf(a); !net.ParseIP(h).IsLoopback() && controlIP == "" {
			controlIP = h
		}
	}
	// Baseline: a wildcard listener (the pre-fix behaviour) in the same process.
	wild, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(wild) }()

	l := dockerLab(t, ctx, rt, "iso-"+strings.ReplaceAll(time.Now().Format("150405.000"), ".", ""))
	db := l.ByRole("database")

	self, err := rt.C.ContainerInspect(ctx, rt.Self)
	if err != nil {
		t.Fatal(err)
	}
	workerLabIP := self.NetworkSettings.Networks[l.Network].IPAddress
	if workerLabIP == "" {
		t.Fatalf("worker not attached to %s", l.Network)
	}
	for _, a := range addrs {
		if hostOf(a) == workerLabIP {
			t.Fatalf("control listener bound to the lab address %s", a)
		}
	}
	if !tcpProbe(t, ctx, rt, l, db, workerLabIP, wild.Addr().(*net.TCPAddr).Port) {
		t.Fatal("probe cannot even reach a wildcard listener on the worker; the test would prove nothing")
	}
	if tcpProbe(t, ctx, rt, l, db, workerLabIP, port) {
		t.Fatalf("lab guest connected to the control-plane port %d on the worker's lab address", port)
	}
	if controlIP != "" && tcpProbe(t, ctx, rt, l, db, controlIP, port) {
		t.Fatalf("lab guest connected to the control-plane address %s:%d", controlIP, port)
	}
	if tcpProbe(t, ctx, rt, l, db, "1.1.1.1", 443) || tcpProbe(t, ctx, rt, l, db, "8.8.8.8", 53) {
		t.Fatal("lab guest reached an external IP: egress not isolated")
	}

	ci, err := rt.C.ContainerInspect(ctx, db.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ci.HostConfig.PortBindings) != 0 || ci.HostConfig.PublishAllPorts {
		t.Fatalf("published ports: %v", ci.HostConfig.PortBindings)
	}
	for p, b := range ci.NetworkSettings.Ports {
		if b != nil {
			t.Fatalf("port %s bound on the host: %v", p, b)
		}
	}
	for _, m := range ci.Mounts {
		if m.Type != "tmpfs" {
			t.Fatalf("unbounded %s mount at %s (storage budget, RL-NFR-12)", m.Type, m.Destination)
		}
	}
}

// RL-NFR-10, RL-FR-34: leftovers of a killed worker whose lease expired must not make Up fail and
// are replaced; a lab with the same ID that still holds a live lease is never removed.
func TestDockerLabUpReplacesStale(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run")
	}
	rt, err := NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	id := "stale-" + strings.ReplaceAll(time.Now().Format("150405.000"), ".", "")
	live := dockerLab(t, ctx, rt, id+"-live")
	if _, err := upDBLab(t, ctx, rt, live.ID, 60); err == nil || domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("Up over a lab with a live lease: %v", err)
	}
	_ = dockerLabLease(t, ctx, rt, id, 10) // never torn down: simulates a killed worker
	time.Sleep(11 * time.Second)           // its lease (minimum 10 s) expires
	l := dockerLab(t, ctx, rt, id)
	if cs, _ := rt.C.ContainerList(ctx, LabelLab+"="+l.ID); len(cs) != 1 {
		t.Fatalf("stale containers kept: %d", len(cs))
	}
}

// RL-FR-11, RL-NFR-12: infrastructure runs with a read-only rootfs (a superuser COPY TO outside
// the tmpfs fails), and an image that ships content under a VOLUME path is reported as an UNKNOWN
// lab note, because the lab mounts an empty size-capped tmpfs over it.
func TestDockerInfraReadOnlyAndShippedVolumeContent(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run")
	}
	rt, err := NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	l := dockerLab(t, ctx, rt, "lab-ro-infra")
	var db *Instance
	for _, in := range l.Instances {
		if in.Role == "database" {
			db = in
		}
	}
	r, err := rt.Exec(ctx, l, db, []string{"psql", "-U", DBUser, "-d", DBName, "-c", "COPY (SELECT 1) TO '/var/lib/rl-escape.txt'"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.ExitCode == 0 || !strings.Contains(string(r.Stderr)+string(r.Stdout), "Read-only file system") {
		t.Fatalf("COPY TO outside the tmpfs must fail on the read-only rootfs: %d %s %s", r.ExitCode, r.Stdout, r.Stderr)
	}
	if got := NotesOf(l); len(got) != 0 {
		t.Fatalf("postgres ships no content under its VOLUME: %v", got)
	}
	// An image VOLUME that contains files (alpine's /etc has content; probe it as a VOLUME path).
	img, err := rt.C.ImageInspect(ctx, "postgres:17.6-bookworm")
	if err != nil {
		t.Skip(err)
	}
	shipped, err := rt.shippedVolumeContent(ctx, img.ID, []string{"/etc", "/var/lib/postgresql/data"})
	if err != nil {
		t.Fatal(err)
	}
	if len(shipped) != 1 || shipped[0] != "/etc" {
		t.Fatalf("shipped volume content: %v", shipped)
	}
}
