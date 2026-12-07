package lab

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// ---------- reaper ordering (RL-NFR-10, RL-FR-34, RL-T-29) ----------

type eventLog struct {
	mu sync.Mutex
	ev []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ev = append(l.ev, e)
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ev)
}

type loggingStore struct {
	storage.Store
	log *eventLog
}

func (s *loggingStore) ListAllProjects(ctx context.Context) ([]storage.Record, error) {
	s.log.add("snapshot")
	return s.Store.ListAllProjects(ctx)
}

type orderReaper struct {
	log  *eventLog
	done chan Ownership
}

func (r *orderReaper) ReapOwned(_ context.Context, _ time.Time, owner func(string) Ownership) ([]string, error) {
	r.log.add("list")
	o := owner("aaaaaaaaaa-reh-1")
	_ = owner("bbbbbbbbbb-reh-1")
	select {
	case r.done <- o:
	default:
	}
	return nil, nil
}

// A lab listed by the reaper was created after its campaign was claimed, so the campaign snapshot
// must be taken after the listing: otherwise a campaign claimed between the two is seen as
// "queued, no lease" (finished) and its fresh lab is destroyed while in use.
func TestRunReaperSnapshotsStoreAfterListing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mem, _ := storage.NewMemStore("")
	pr, _ := storage.NewRecord(storage.KindProject, "p", "p", map[string]any{"id": "p"})
	_ = mem.Put(ctx, pr)
	soon := time.Now().Add(time.Hour)
	putCampaign(t, mem, "p", "cmp_aaaaaaaaaa11", domain.StateRehearsing, &soon)
	log := &eventLog{}
	r := &orderReaper{log: log, done: make(chan Ownership, 1)}
	go RunReaper(ctx, r, &loggingStore{Store: mem, log: log}, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	select {
	case o := <-r.done:
		if o != OwnerActive {
			t.Fatalf("live campaign not active: %v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reaper did not run")
	}
	if got := log.all(); strings.Join(got, ",") != "list,snapshot" {
		t.Fatalf("store snapshot must follow the listing, exactly once per pass: %v", got)
	}
}

// DockerRuntime.ReapOwned must list every lab object before it consults the ownership oracle.
func TestDockerReapOwnedListsBeforeOwnership(t *testing.T) {
	log := &eventLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/networks"):
			log.add("networks")
			_, _ = w.Write([]byte(`[{"Id":"n1","Name":"rl-aaaaaaaaaa-reh-1","Labels":{"` + LabelLab + `":"aaaaaaaaaa-reh-1","` + LabelLease + `":"1"}}]`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/json"):
			log.add("containers")
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	c, err := NewDockerClient("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	d := &DockerRuntime{C: c}
	if _, err := d.ReapOwned(context.Background(), time.Now(), func(string) Ownership {
		log.add("owner")
		return OwnerActive
	}); err != nil {
		t.Fatal(err)
	}
	got := log.all()
	first := slices.Index(got, "owner")
	if first < 0 || !slices.Contains(got[:first], "networks") || !slices.Contains(got[:first], "containers") {
		t.Fatalf("ownership consulted before every lab object was listed: %v", got)
	}
}

// ---------- broker URLs without userinfo (RL-FR-11) ----------

// The lab broker only knows the ephemeral identity (the guest account is loopback-only and is not
// created), so every broker URL gets it, with or without userinfo in the repository value.
func TestBrokerURLAlwaysGetsLabIdentity(t *testing.T) {
	infra := map[string]string{"rabbitmq": "broker"}
	env, _ := rewriteEnv(map[string]string{"AMQP_URL": "amqp://rabbitmq:5672/"}, infra)
	if env["AMQP_URL"] != "amqp://"+DBUser+":"+LabSecretValue+"@rabbitmq:5672/" {
		t.Fatalf("broker URL without userinfo: %q", env["AMQP_URL"])
	}
}

// ---------- credential scrubber gaps (RL-FR-11, RL-NFR-12) ----------

func TestRewriteEnvCredentialsInOptionsAndQueries(t *testing.T) {
	infra := map[string]string{"redis": "cache", "api": "service"}
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJwcm9kLXVzZXIifQ.c2lnbmF0dXJlLXByb2Q"
	env, dropped := rewriteEnv(map[string]string{
		"JAVA_OPTS":  "-Xmx512m -Dspring.datasource.password=prodpass",
		"ARGS":       "--verbose --password=prodpass",
		"REDIS_URL":  "redis://redis:6379/0?password=prodpass&db=1",
		"API_URL":    "http://api:8000/?token=prodpass&mode=x",
		"CLIENT_CFG": jwt,
		"MODE":       "x",
	}, infra)
	for _, k := range []string{"JAVA_OPTS", "ARGS", "CLIENT_CFG"} {
		if _, ok := env[k]; ok || !contains(dropped, k) {
			t.Errorf("%s: credential in a value kept: %q (dropped %v)", k, env[k], dropped)
		}
	}
	if env["REDIS_URL"] != "redis://redis:6379/0?db=1" {
		t.Errorf("cache URL query credential kept: %q", env["REDIS_URL"])
	}
	if env["API_URL"] != "http://api:8000/?mode=x" {
		t.Errorf("service URL query credential kept: %q", env["API_URL"])
	}
	for k, v := range env {
		if strings.Contains(v, "prodpass") || strings.Contains(v, "eyJ") {
			t.Errorf("%s carries a repository credential: %q", k, v)
		}
	}
	// Validate (the launcher's last line) refuses the same shapes.
	base := warehouseManifest(t)
	for name, v := range map[string]string{
		"java option": "-Dspring.datasource.password=prodpass",
		"cli flag":    "--password=prodpass",
		"url query":   "http://api:8000/?token=prodpass",
		"jwt":         jwt,
	} {
		m := base
		m.Containers = append([]ContainerDecl(nil), base.Containers...)
		m.Containers[1].Env = map[string]string{"OPTS": v}
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted by Validate", name)
		}
	}
}

// ---------- unmodelled components are machine-readable (RL-FR-11; UNKNOWN is never pass) ----------

func TestUnmodeledNotes(t *testing.T) {
	notes := []string{"api@old: env X dropped (external endpoint or credential)",
		UnknownNotePrefix + "out-of-scope job backfill is not modeled in the lab (role \"job\" not supported)"}
	got := Unmodeled(notes)
	if len(got) != 1 || !strings.Contains(got[0], "backfill") {
		t.Fatalf("unmodelled components: %v", got)
	}
}

// ---------- out-of-scope (fixed) services (RL-FR-11, RL-NFR-12) ----------

// Out-of-scope services are third-party images that usually drop privileges in their entrypoint
// and write caches: they get the infrastructure capability set and a writable /var/cache tmpfs on
// top of the read-only rootfs.
func TestFixedServiceSpec(t *testing.T) {
	l := &Lab{ID: "lab-1", Network: "rl-lab-1", Instances: map[string]*Instance{}}
	c := ContainerDecl{Name: "frontend", Image: "x@" + fakeDigest, Role: "service", Service: "frontend", Version: FixedVersion, MemoryMB: 512, CPUs: 1, Tmpfs: []string{"/tmp"}}
	s := containerSpec(l, c, 0, []string{"frontend"}, nil)
	if !s.ReadOnly {
		t.Fatal("fixed services keep a read-only rootfs")
	}
	for _, cp := range []string{"SETUID", "SETGID", "CHOWN"} {
		if !slices.Contains(s.CapAdd, cp) {
			t.Errorf("fixed service lacks %s: %v", cp, s.CapAdd)
		}
	}
	for _, p := range []string{"/tmp", "/var/tmp", "/run", "/var/cache"} {
		if s.Tmpfs[p] <= 0 {
			t.Errorf("%s not writable: %v", p, s.Tmpfs)
		}
	}
	under := ContainerDecl{Name: "api-new", Image: "x@" + fakeDigest, Role: "service", Service: "api", Version: "new", MemoryMB: 512, CPUs: 1}
	if us := containerSpec(l, under, 0, []string{"api"}, nil); len(us.CapAdd) != 0 {
		t.Errorf("services under test must keep every capability dropped: %v", us.CapAdd)
	}
}

// Up starts an out-of-scope service from a real third-party image (redis: chowns its VOLUME and
// drops privileges) on a read-only rootfs and it stays up. Requires ROLLOUTLAB_TEST_DOCKER=1.
func TestDockerUpStartsFixedService(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run")
	}
	rt, err := NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	img, err := rt.C.ImageInspect(ctx, "redis:7.4-alpine")
	if err != nil {
		t.Skip("redis image not present: ", err)
	}
	m := Manifest{APIVersion: ManifestVersion, LabID: "it-fx-" + time.Now().Format("150405"), Project: "test", LeaseSeconds: 60}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: "sessions", Image: img.ID, Role: "service", Service: "sessions", Version: FixedVersion,
		Port: 6379, MemoryMB: 256, CPUs: 1, Tmpfs: []string{"/tmp"}}}
	l, err := rt.Up(ctx, m)
	if err != nil {
		t.Fatalf("out-of-scope service did not start: %v", err)
	}
	defer func() { _ = rt.Down(context.Background(), l) }()
	var in *Instance
	for _, i := range l.Instances {
		in = i
	}
	time.Sleep(2 * time.Second)
	ci, err := rt.C.ContainerInspect(ctx, in.ID)
	if err != nil || !ci.State.Running {
		logs, _ := rt.C.Logs(ctx, in.ID, 30)
		t.Fatalf("fixed service exited: %v %s", err, logs)
	}
	r, err := rt.Exec(ctx, l, in, []string{"redis-cli", "set", "k", "v"}, nil)
	if err != nil || r.ExitCode != 0 || !strings.Contains(string(r.Stdout), "OK") {
		t.Fatalf("fixed service not usable: %v %+v", err, r)
	}
}

// ---------- control-plane listeners (RL-FR-11, RL-NFR-12, RL-T-10) ----------

// ControlListeners is what serve uses: with a Docker engine it never binds an address inside a lab
// subnet, even for a wildcard listen address, and whether or not the process is a container.
func TestControlListenersSkipLabSubnets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/networks") {
			// Pretend loopback is a lab subnet so the test can observe the exclusion locally.
			_, _ = w.Write([]byte(`[{"Id":"n1","Name":"rl-x","Labels":{"` + LabelLab + `":"x"},"IPAM":{"Config":[{"Subnet":"127.0.0.0/8"}]}}]`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c, err := NewDockerClient("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, self := range []string{"", "worker-container"} {
		d := &DockerRuntime{C: c, Self: self}
		if _, _, err := ControlListeners(ctx, d, "127.0.0.1:0"); err == nil {
			t.Fatalf("self=%q: explicit lab-subnet address accepted", self)
		}
		lns, addrs, err := ControlListeners(ctx, d, "0.0.0.0:0")
		if err != nil {
			if strings.Contains(err.Error(), "no non-lab interface") {
				t.Skip("no non-loopback interface on this host")
			}
			t.Fatal(err)
		}
		for _, ln := range lns {
			ip := ln.Addr().(*net.TCPAddr).IP
			_ = ln.Close()
			if ip.IsLoopback() || ip.IsUnspecified() {
				t.Errorf("self=%q: listener on %v (addrs %v)", self, ip, addrs)
			}
		}
		if len(lns) == 0 || len(lns) != len(addrs) {
			t.Fatalf("self=%q: listeners %d addrs %v", self, len(lns), addrs)
		}
	}
	// Without a Docker engine the listen address is used as is.
	lns, addrs, err := ControlListeners(ctx, nil, "127.0.0.1:0")
	if err != nil || len(lns) != 1 || addrs[0] != "127.0.0.1:0" {
		t.Fatalf("no docker: %v %v", addrs, err)
	}
	_ = lns[0].Close()
}

// ---------- stale-lab cleanup in Up (RL-NFR-10, RL-FR-34) ----------

// upEngine is a fake Docker engine holding one existing object set for a lab ID; it records every
// destructive call and fails network creation so Up stops right after its stale-lab check.
func upEngine(t *testing.T, labID string, leaseExp int64, deletes *[]string) *DockerClient {
	t.Helper()
	var mu sync.Mutex
	lease := strconv.FormatInt(leaseExp, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			mu.Lock()
			*deletes = append(*deletes, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(r.URL.Path, "/images/"):
			_, _ = w.Write([]byte(`{"Id":"` + fakeDigest + `"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[{"Id":"c-old","Labels":{"` + LabelLab + `":"` + labID + `","` + LabelLease + `":"` + lease + `"}}]`))
		case strings.HasSuffix(r.URL.Path, "/networks") && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[{"Id":"n-old","Name":"rl-` + labID + `","Labels":{"` + LabelLab + `":"` + labID + `","` + LabelLease + `":"` + lease + `"}}]`))
		case strings.HasSuffix(r.URL.Path, "/networks/create"):
			http.Error(w, `{"message":"stop here"}`, http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := NewDockerClient("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func upManifest(id string) Manifest {
	m := Manifest{APIVersion: ManifestVersion, LabID: id, Project: "test", LeaseSeconds: 60}
	m.Network.Internal = true
	m.Containers = []ContainerDecl{{Name: DBHost, Image: fakeDigest, Role: "database", Port: 5432,
		Env: map[string]string{"POSTGRES_USER": DBUser, "POSTGRES_PASSWORD": LabSecretValue, "POSTGRES_DB": DBName}}}
	return m
}

// Up never deletes a lab with the same ID whose lease is still live (another attempt may own it);
// it refuses instead. Leftovers whose lease expired are removed before the new lab is created.
func TestUpRefusesToRemoveLiveLabWithSameID(t *testing.T) {
	ctx := context.Background()
	var deletes []string
	d := &DockerRuntime{C: upEngine(t, "x-live", time.Now().Add(time.Hour).Unix(), &deletes)}
	if _, err := d.Up(ctx, upManifest("x-live")); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("Up over a live lab: %v", err)
	}
	if len(deletes) != 0 {
		t.Fatalf("Up removed objects of a live lab: %v", deletes)
	}

	deletes = nil
	d = &DockerRuntime{C: upEngine(t, "x-dead", time.Now().Add(-time.Minute).Unix(), &deletes)}
	if _, err := d.Up(ctx, upManifest("x-dead")); err == nil || !strings.Contains(err.Error(), "stop here") {
		t.Fatalf("Up over an expired leftover: %v", err)
	}
	if !slices.ContainsFunc(deletes, func(p string) bool { return strings.HasSuffix(p, "/containers/c-old") }) {
		t.Fatalf("expired leftover not removed: %v", deletes)
	}
}

// Lab IDs handed to Up are unique per creation, so a stale worker or the reaper removing a leftover
// by ID can never touch the lab of the attempt that now owns the campaign. The campaign prefix the
// reaper maps ownership by and the purpose suffix are kept.
func TestUniqueLabID(t *testing.T) {
	a, b := UniqueLabID("abcdefghij-k1-r1-rb"), UniqueLabID("abcdefghij-k1-r1-rb")
	if a == b {
		t.Fatalf("lab IDs not unique: %s", a)
	}
	if labKey(a) != "abcdefghij" || !strings.HasSuffix(a, "-k1-r1-rb") {
		t.Fatalf("campaign prefix or suffix lost: %s", a)
	}
	if c := UniqueLabID("t-r2-rev"); !strings.HasSuffix(c, "-t-r2-rev") || c == "t-r2-rev" {
		t.Fatalf("non-campaign lab id: %s", c)
	}
}
