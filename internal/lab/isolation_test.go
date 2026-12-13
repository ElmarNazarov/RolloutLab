package lab

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// ---------- credentials (RL-FR-11, RL-NFR-12: repository credentials are never reused) ----------

func TestRewriteEnvCredentialValues(t *testing.T) {
	infra := map[string]string{"postgres": "database", "db": "database", "rabbitmq": "broker", "redis": "cache"}
	env, dropped := rewriteEnv(map[string]string{
		"DATABASE_URL":      "Postgres://admin:prodpass@prod-db.corp/app", // upper-case scheme, external host
		"LAB_DB_URL":        "POSTGRES://admin:prodpass@db:5432/app",      // upper-case scheme, lab database
		"PG_DSN":            "host=prod-db user=admin password=prodpass",  // libpq keyword DSN
		"DB_PASS":           "prodpass",
		"AUTH":              "Basic YWRtaW46cHJvZHBhc3M=",
		"JWT_SIGNING_KEY":   "k",
		"AWS_ACCESS_KEY_ID": "id-of-prod-user",
		"SOME_SETTING":      "AKIAIOSFODNN7EXAMPLE", // credential-shaped value under a harmless key
		"PEM":               "-----BEGIN PRIVATE KEY-----\nabc",
		"MODE":              "x",
	}, infra)
	if env["MODE"] != "x" {
		t.Fatalf("plain config lost: %v", env)
	}
	if env["LAB_DB_URL"] != DSN() {
		t.Fatalf("lab database URL not rewritten: %q", env["LAB_DB_URL"])
	}
	for _, k := range []string{"DB_PASS", "AUTH", "JWT_SIGNING_KEY", "AWS_ACCESS_KEY_ID"} {
		if env[k] != LabSecretValue {
			t.Errorf("%s not replaced by an ephemeral credential: %q", k, env[k])
		}
	}
	for _, k := range []string{"DATABASE_URL", "PG_DSN", "SOME_SETTING", "PEM"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s leaked into the lab: %q", k, env[k])
		}
		if !contains(dropped, k) {
			t.Errorf("%s not reported as dropped: %v", k, dropped)
		}
	}
	for k, v := range env {
		if strings.Contains(v, "prodpass") || strings.Contains(v, "AKIA") || strings.Contains(v, "prod-user") {
			t.Errorf("%s carries a repository credential: %q", k, v)
		}
	}
}

func TestValidateRejectsCredentialValues(t *testing.T) {
	base := warehouseManifest(t)
	for name, env := range map[string]map[string]string{
		"keyword dsn":   {"PG_DSN": "host=x user=y password=z"},
		"url userinfo":  {"UPSTREAM": "HTTP://u:secretpw@x/"},
		"access key":    {"X": "AKIAIOSFODNN7EXAMPLE"},
		"db pass key":   {"DB_PASS": "real"},
		"signing key":   {"JWT_SIGNING_KEY": "real"},
		"auth header":   {"AUTH": "Bearer real"},
		"credential id": {"AWS_ACCESS_KEY_ID": "AKIA"},
	} {
		m := base
		m.Containers = append([]ContainerDecl(nil), base.Containers...)
		m.Containers[1].Env = env
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	m := base
	m.Containers = append([]ContainerDecl(nil), base.Containers...)
	m.Containers[1].Env = map[string]string{"DATABASE_DSN": DSN(), "DB_PASSWORD": LabSecretValue}
	if err := m.Validate(); err != nil {
		t.Fatalf("ephemeral lab credentials rejected: %v", err)
	}
}

// ---------- broker / cache URLs (RL-FR-11) ----------

func TestRewriteEnvKeepsLabInfraURLs(t *testing.T) {
	infra := map[string]string{"postgres": "database", "rabbitmq": "broker", "redis": "cache", "frontend": "service"}
	env, dropped := rewriteEnv(map[string]string{
		"AMQP_URL":     "amqp://guest:realpw@rabbitmq:5672/vhost",
		"REDIS_URL":    "redis://:realpw@redis:6379/0",
		"FRONTEND_URL": "http://frontend:80/",
		"EXTERNAL":     "https://payments.example.com",
	}, infra)
	if env["AMQP_URL"] != "amqp://"+DBUser+":"+LabSecretValue+"@rabbitmq:5672/vhost" {
		t.Errorf("broker URL: %q", env["AMQP_URL"])
	}
	if env["REDIS_URL"] != "redis://redis:6379/0" {
		t.Errorf("cache URL: %q", env["REDIS_URL"])
	}
	if env["FRONTEND_URL"] != "http://frontend:80/" {
		t.Errorf("lab service URL: %q", env["FRONTEND_URL"])
	}
	if len(dropped) != 1 || dropped[0] != "EXTERNAL" {
		t.Errorf("dropped: %v", dropped)
	}
}

// ---------- out-of-scope services (RL-FR-11) ----------

func TestBuildOutOfScopeServices(t *testing.T) {
	inv := &inventory.Inventory{
		Services: []inventory.Service{{Name: "api", Kind: "http", OldImage: "api:1", NewImage: "api:2", Port: 8000,
			OldEnv: map[string]string{"DATABASE_URL": "postgres://u:p@postgres/app", "FRONT": "http://frontend/"}}},
		Infrastructure: []inventory.TopoService{
			{Name: "postgres", Role: "database", Image: "postgres:17"},
			{Name: "frontend", Role: "service", Kind: "http", Image: "nginx:1", Port: 80, Env: map[string]string{"API": "http://api:8000", "TOKEN": "real"}},
			{Name: "mailer", Role: "worker", Kind: "worker", Image: "mailer:1"},
			{Name: "unpinned", Role: "service", Image: "unpinned:1"},
			{Name: "backfill", Role: "job", Kind: "job", Image: "job:1"},
		},
	}
	imgs := map[string]string{}
	for _, i := range []string{"api:1", "api:2", "postgres:17", "nginx:1", "mailer:1", "job:1"} {
		imgs[i] = i + "@" + fakeDigest
	}
	m, notes, err := Build("lab-oos", "p", inv, imgs, 600)
	if err != nil {
		t.Fatalf("out-of-scope services must not break the build: %v", err)
	}
	front, ok := (&Lab{Manifest: m}).Decl("frontend")
	if !ok || front.Role != "service" || front.Service != "frontend" || front.Version != FixedVersion || front.Port != 80 {
		t.Fatalf("frontend: %+v", front)
	}
	if front.Env["API"] != "http://api:8000" || front.Env["TOKEN"] != LabSecretValue {
		t.Fatalf("frontend env not rewritten: %v", front.Env)
	}
	if w, ok := (&Lab{Manifest: m}).Decl("mailer"); !ok || w.Role != "worker" || w.Version != FixedVersion {
		t.Fatalf("mailer: %+v", w)
	}
	api, _ := (&Lab{Manifest: m}).Decl("api-old")
	if api.Env["FRONT"] != "http://frontend/" {
		t.Fatalf("URL to an in-lab service dropped: %v", api.Env)
	}
	for _, n := range []string{"backfill", "unpinned"} {
		if _, ok := (&Lab{Manifest: m}).Decl(n); ok {
			t.Errorf("%s should not be in the lab", n)
		}
		found := false
		for _, s := range notes {
			if strings.Contains(s, n) && strings.Contains(s, "UNKNOWN") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s not reported as an UNKNOWN coverage note: %v", n, notes)
		}
	}
}

// ---------- kube objects admissible under restricted PSA (RL-FR-11, RL-FR-35) ----------

var dns1123Label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var labelValue = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?)?$`)

func TestKubeObjectsRestrictedAdmissible(t *testing.T) {
	m := warehouseManifest(t)
	m.LabID = "Lab_" + strings.Repeat("x.", 50) + "Z"
	other := m
	other.LabID = strings.ToLower(m.LabID)
	objs, err := KubeObjects(m, map[string]int{"api-old": 1, "api-new": 1})
	if err != nil {
		t.Fatal(err)
	}
	objs2, err := KubeObjects(other, map[string]int{"api-old": 1})
	if err != nil {
		t.Fatal(err)
	}
	ns := objs[0]["metadata"].(obj)["name"].(string)
	if !dns1123Label.MatchString(ns) {
		t.Fatalf("namespace %q is not a DNS-1123 label", ns)
	}
	if ns2 := objs2[0]["metadata"].(obj)["name"].(string); ns2 == ns {
		t.Fatalf("lab IDs differing by case share namespace %s", ns)
	}
	if ann, _ := objs[0]["metadata"].(obj)["annotations"].(obj); ann[LabelLab] != m.LabID {
		t.Fatalf("raw lab ID not kept as annotation: %v", ann)
	}
	pods := 0
	for _, o := range objs {
		md := o["metadata"].(obj)
		for k, v := range asObj(md["labels"]) {
			if !labelValue.MatchString(fmt.Sprint(v)) {
				t.Errorf("%s %s: label %s=%q invalid", o["kind"], md["name"], k, v)
			}
		}
		if o["kind"] != "Pod" {
			continue
		}
		pods++
		if !dns1123Label.MatchString(md["name"].(string)) {
			t.Errorf("pod name %q invalid", md["name"])
		}
		spec := o["spec"].(obj)
		psc := asObj(spec["securityContext"])
		for _, c := range spec["containers"].([]obj) {
			sc := c["securityContext"].(obj)
			nonRoot := sc["runAsNonRoot"] == true || psc["runAsNonRoot"] == true
			if !nonRoot || sc["allowPrivilegeEscalation"] != false {
				t.Errorf("pod %s violates restricted PSA: %v", md["name"], sc)
			}
			if u, ok := sc["runAsUser"].(int); ok && u == 0 {
				t.Errorf("pod %s runs as uid 0", md["name"])
			}
			if fmt.Sprint(asObj(sc["capabilities"])["drop"]) != "[ALL]" || asObj(sc["seccompProfile"])["type"] != "RuntimeDefault" {
				t.Errorf("pod %s: caps/seccomp %v", md["name"], sc)
			}
		}
		for _, v := range asSlice(spec["volumes"]) {
			if _, ok := v["emptyDir"]; !ok {
				t.Errorf("pod %s: non-emptyDir volume %v", md["name"], v)
			}
		}
	}
	if pods != 3 {
		t.Fatalf("pods: %d", pods)
	}
}

func asObj(v any) obj {
	o, _ := v.(obj)
	return o
}

func asSlice(v any) []obj {
	s, _ := v.([]obj)
	return s
}

// ---------- container hardening / storage budget (RL-NFR-12, RL-FR-34) ----------

func TestContainerSpecStorageBounds(t *testing.T) {
	m := warehouseManifest(t)
	l := &Lab{ID: "lab-1", Network: "rl-lab-1", Manifest: m, Instances: map[string]*Instance{}}
	api, _ := l.Decl("api-new")
	s := containerSpec(l, api, 0, []string{"api"}, []string{"/data"})
	if !s.ReadOnly {
		t.Fatal("service containers must have a read-only rootfs")
	}
	for _, p := range []string{"/tmp", "/data"} {
		if s.Tmpfs[p] <= 0 {
			t.Errorf("%s not on a size-capped tmpfs: %v", p, s.Tmpfs)
		}
	}
	db, _ := l.Decl(DBHost)
	ds := containerSpec(l, db, 0, []string{DBHost}, []string{"/var/lib/postgresql/data"})
	if ds.Tmpfs["/var/lib/postgresql/data"] <= 0 || ds.Tmpfs["/var/lib/postgresql/data"] >= db.MemoryMB {
		t.Fatalf("database data dir must be a tmpfs bounded below the memory limit: %v (mem %d)", ds.Tmpfs, db.MemoryMB)
	}
	body := createBody(s)
	host := body["HostConfig"].(map[string]any)
	if host["ReadonlyRootfs"] != true || host["PublishAllPorts"] != false || len(host["Binds"].([]string)) != 0 {
		t.Fatalf("host config: %v", host)
	}
	if _, ok := host["PortBindings"]; ok {
		t.Fatal("port bindings must never be set")
	}
	tm := host["Tmpfs"].(map[string]string)
	if !strings.Contains(tm["/data"], "size=") {
		t.Fatalf("tmpfs without size: %v", tm)
	}
}

// ---------- exec exit status (RL-FR-23: unfinished or broken execs are never success) ----------

type fakeEngine struct {
	frames    []byte
	truncate  bool
	execState string
	polls     atomic.Int32
}

func (f *fakeEngine) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/exec") && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"Id":"e1"}`))
		case strings.HasSuffix(r.URL.Path, "/exec/e1/start"):
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("no hijacker")
				return
			}
			_, _ = io.Copy(io.Discard, r.Body)
			conn, bw, err := hj.Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_, _ = bw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			_, _ = bw.Write(f.frames)
			_ = bw.Flush()
		case strings.HasSuffix(r.URL.Path, "/exec/e1/json"):
			f.polls.Add(1)
			_, _ = w.Write([]byte(f.execState))
		default:
			http.NotFound(w, r)
		}
	})
}

func frame(stream byte, data string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(data)))
	return append(h, data...)
}

func fakeClient(t *testing.T, f *fakeEngine) *DockerClient {
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	c, err := NewDockerClient("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestExecExitCode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ok := &fakeEngine{frames: frame(1, "dump"), execState: `{"Running":false,"ExitCode":3}`}
	r, err := fakeClient(t, ok).Exec(ctx, "c1", []string{"x"}, nil, nil)
	if err != nil || r.ExitCode != 3 || string(r.Stdout) != "dump" {
		t.Fatalf("finished exec: %v %+v", err, r)
	}

	running := &fakeEngine{frames: frame(1, "partial"), execState: `{"Running":true,"ExitCode":null}`}
	sctx, scancel := context.WithTimeout(ctx, 2*time.Second)
	defer scancel()
	if r, err := fakeClient(t, running).Exec(sctx, "c1", []string{"x"}, nil, nil); err == nil {
		t.Fatalf("still-running exec reported as finished: %+v", r)
	}

	null := &fakeEngine{frames: frame(1, "x"), execState: `{"Running":false,"ExitCode":null}`}
	if r, err := fakeClient(t, null).Exec(ctx, "c1", []string{"x"}, nil, nil); err == nil {
		t.Fatalf("null exit code reported as %+v", r)
	}

	full := frame(1, "0123456789")
	broken := &fakeEngine{frames: full[:12], execState: `{"Running":false,"ExitCode":0}`}
	if r, err := fakeClient(t, broken).Exec(ctx, "c1", []string{"x"}, nil, nil); err == nil {
		t.Fatalf("truncated stream reported as success: %+v", r)
	}
}

// ---------- reaper (RL-NFR-10, RL-FR-34, RL-T-29) ----------

func TestReapDecision(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	live, expired := now.Add(time.Hour).Unix(), now.Add(-time.Second).Unix()
	cases := []struct {
		exp  int64
		o    Ownership
		want bool
	}{
		{live, OwnerActive, false}, {expired, OwnerActive, false}, // live campaigns are never reaped
		{live, OwnerFinished, true}, {expired, OwnerFinished, true}, // finished/abandoned: reaped at once
		{live, OwnerUnknown, false}, {expired, OwnerUnknown, true}, // unowned: lease expiry only
	}
	for _, c := range cases {
		if got := reapable(c.exp, now, c.o); got != c.want {
			t.Errorf("exp=%d owner=%v: got %v", c.exp, c.o, got)
		}
	}
}

func putCampaign(t *testing.T, st storage.Store, project, id string, state domain.CampaignState, leaseUntil *time.Time) {
	t.Helper()
	doc := map[string]any{"id": id, "project": project, "state": state}
	if leaseUntil != nil {
		doc["lease"] = map[string]any{"worker": "w1", "until": *leaseUntil}
	}
	r, err := storage.NewRecord(storage.KindCampaign, project, id, doc)
	if err != nil {
		t.Fatal(err)
	}
	r.Status = string(state)
	if err := st.Put(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func TestStoreOwnership(t *testing.T) {
	ctx := context.Background()
	st, err := storage.NewMemStore("")
	if err != nil {
		t.Fatal(err)
	}
	pr, _ := storage.NewRecord(storage.KindProject, "p", "p", map[string]any{"id": "p"})
	pr.Key = "p"
	if err := st.Put(ctx, pr); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	soon, past, blip := now.Add(time.Minute), now.Add(-2*LeaseGrace), now.Add(-LeaseGrace/2)
	putCampaign(t, st, "p", "cmp_aaaaaaaaaa11", domain.StateRehearsing, &soon) // live worker
	putCampaign(t, st, "p", "cmp_bbbbbbbbbb11", domain.StateRehearsing, &past) // worker died
	putCampaign(t, st, "p", "cmp_gggggggggg11", domain.StateRehearsing, &blip) // heartbeat late: grace
	putCampaign(t, st, "p", "cmp_cccccccccc11", domain.StateCompleted, nil)    // terminal
	putCampaign(t, st, "p", "cmp_dddddddddd11", domain.StateCancelled, nil)    // cancelled
	putCampaign(t, st, "p", "cmp_eeeeeeeeee11", domain.StateQueued, nil)       // requeued, not yet claimed
	owner, err := StoreOwnership(ctx, st, now)
	if err != nil {
		t.Fatal(err)
	}
	for lab, want := range map[string]Ownership{
		"aaaaaaaaaa-reh-123":  OwnerActive,
		"bbbbbbbbbb-k1-r1-rb": OwnerFinished,
		"cccccccccc-reh-1":    OwnerFinished,
		"dddddddddd-k0-r0-rb": OwnerFinished,
		"eeeeeeeeee-reh-9":    OwnerFinished,
		"gggggggggg-reh-2":    OwnerUnknown, // lease lapsed within LeaseGrace: lab-lease label decides
		"ffffffffff-reh-1":    OwnerUnknown,
		"it-120000":           OwnerUnknown,
	} {
		if got := owner(lab); got != want {
			t.Errorf("%s: got %v want %v", lab, got, want)
		}
	}
}

type fakeReaper struct {
	calls atomic.Int32
	seen  chan Ownership
}

func (f *fakeReaper) ReapOwned(_ context.Context, _ time.Time, owner func(string) Ownership) ([]string, error) {
	f.calls.Add(1)
	select {
	case f.seen <- owner("aaaaaaaaaa-reh-1"):
	default:
	}
	return nil, nil
}

// RunReaper is what every worker process (serve --worker, worker, mcp) starts.
func TestRunReaperConsultsStore(t *testing.T) {
	st, _ := storage.NewMemStore("")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, _ := storage.NewRecord(storage.KindProject, "p", "p", map[string]any{"id": "p"})
	_ = st.Put(ctx, pr)
	soon := time.Now().Add(time.Hour)
	putCampaign(t, st, "p", "cmp_aaaaaaaaaa11", domain.StateRehearsing, &soon)
	f := &fakeReaper{seen: make(chan Ownership, 1)}
	go RunReaper(ctx, f, st, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
	select {
	case o := <-f.seen:
		if o != OwnerActive {
			t.Fatalf("reaper did not see the live campaign as active: %v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reaper did not run at start-up")
	}
}

// ---------- control plane unreachable from labs (RL-FR-11, RL-NFR-12, RL-T-10) ----------

func TestControlAddrsExcludeLabNetworks(t *testing.T) {
	_, labNet, _ := net.ParseCIDR("172.30.0.0/16")
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("172.18.0.3"), net.ParseIP("172.30.0.2"),
		net.ParseIP("fe80::1"), net.ParseIP("fd00::3")}
	got := controlAddrs(ips, []*net.IPNet{labNet}, "8480", true, false)
	want := []string{"127.0.0.1:8480", "172.18.0.3:8480"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("v4: %v", got)
	}
	got = controlAddrs(ips, []*net.IPNet{labNet}, "8480", true, true)
	if strings.Join(got, ",") != "127.0.0.1:8480,172.18.0.3:8480,[fd00::3]:8480" {
		t.Fatalf("dual: %v", got)
	}
	if _, err := explicitControlAddr(context.Background(), "172.30.0.2:8480", []*net.IPNet{labNet}, nil); err == nil {
		t.Fatal("listening on a lab network address accepted")
	}
}

// RL-FR-11, RL-NFR-12: a host name is resolved and refused when any address lies on a lab network
// or when it does not resolve at all.
func TestExplicitControlAddrResolvesNames(t *testing.T) {
	_, labNet, _ := net.ParseCIDR("172.30.0.0/16")
	nets := []*net.IPNet{labNet}
	lookup := func(_ context.Context, host string) ([]net.IPAddr, error) {
		switch host {
		case "lab-alias":
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.5")}, {IP: net.ParseIP("172.30.0.9")}}, nil
		case "ctl":
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.5")}}, nil
		}
		return nil, errors.New("no such host")
	}
	ctx := context.Background()
	if _, err := explicitControlAddr(ctx, "lab-alias:8480", nets, lookup); err == nil {
		t.Fatal("host name resolving to a lab network address accepted")
	}
	if _, err := explicitControlAddr(ctx, "nowhere:8480", nets, lookup); err == nil {
		t.Fatal("unresolvable host name accepted")
	}
	// A host name is bound by the address that was checked, never re-resolved at bind time
	// (no check-then-use gap, RL-FR-11, RL-NFR-12).
	if a, err := explicitControlAddr(ctx, "ctl:8480", nets, lookup); err != nil || len(a) != 1 || a[0] != "10.0.0.5:8480" {
		t.Fatalf("non-lab host name: %q %v, want the checked IP 10.0.0.5:8480", a, err)
	}
	if a, err := explicitControlAddr(ctx, "127.0.0.1:8480", nets, lookup); err != nil || len(a) != 1 || a[0] != "127.0.0.1:8480" {
		t.Fatalf("loopback refused: %q %v", a, err)
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// RL-FR-11, RL-NFR-12: infrastructure containers (database, broker, cache) also run with a
// read-only rootfs; their only writable paths are size-capped tmpfs mounts (scratch dirs, the
// role's runtime dirs and every image VOLUME), so neither a fixture nor a superuser COPY TO or
// lo_export can write outside a bounded, throwaway filesystem.
func TestInfraContainersReadOnlyRootfs(t *testing.T) {
	m := warehouseManifest(t)
	m.Containers = append(m.Containers,
		ContainerDecl{Name: "queue", Image: "rabbitmq@sha256:" + strings.Repeat("b", 64), Role: "broker", MemoryMB: 1024},
		ContainerDecl{Name: "redis", Image: "redis@sha256:" + strings.Repeat("c", 64), Role: "cache", MemoryMB: 1024})
	l := &Lab{ID: "lab-1", Network: "rl-lab-1", Manifest: m, Instances: map[string]*Instance{}}
	for _, name := range []string{DBHost, "queue", "redis"} {
		c, ok := l.Decl(name)
		if !ok {
			t.Fatalf("no %s", name)
		}
		s := containerSpec(l, c, 0, []string{name}, []string{"/data"})
		if !s.ReadOnly {
			t.Errorf("%s (%s) has a writable rootfs", name, c.Role)
		}
		for _, p := range []string{"/tmp", "/var/tmp", "/run", "/data"} {
			if s.Tmpfs[p] <= 0 {
				t.Errorf("%s: %s is not a size-capped tmpfs: %v", name, p, s.Tmpfs)
			}
		}
		total := 0
		for _, mb := range s.Tmpfs {
			total += mb
		}
		if c.Role == "database" && s.Tmpfs["/var/run/postgresql"] <= 0 {
			t.Errorf("database socket dir is not writable: %v", s.Tmpfs)
		}
		if host := createBody(s)["HostConfig"].(map[string]any); host["ReadonlyRootfs"] != true {
			t.Errorf("%s: create body has a writable rootfs", name)
		}
	}
}

// RL-FR-11: paths a service declares writable get a size-capped tmpfs; everything else stays
// read-only.
func TestDeclaredWritablePathsBecomeTmpfs(t *testing.T) {
	m := warehouseManifest(t)
	l := &Lab{ID: "lab-1", Network: "rl-lab-1", Manifest: m, Instances: map[string]*Instance{}}
	api, _ := l.Decl("api-new")
	api.Tmpfs = append(api.Tmpfs, "/app/cache")
	s := containerSpec(l, api, 0, []string{"api"}, nil)
	if !s.ReadOnly || s.Tmpfs["/app/cache"] <= 0 {
		t.Fatalf("declared writable path: %+v", s)
	}
}
