package rehearsal

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

func res(inv string, st oracle.Status, sparse bool) oracle.Result {
	return oracle.Result{Invariant: inv, Status: st, Sparse: sparse, Detail: string(st)}
}

// RL-FR-22, RL-FR-23, RL-FR-21: a recovery window passes only when every applicable invariant was
// evaluated and passed; an invariant that was only sparse there was never checked after recovery.
func TestJudgeRecoveryWindow(t *testing.T) {
	for _, c := range []struct {
		name string
		rs   []oracle.Result
		want oracle.Status
	}{
		{"all pass", []oracle.Result{res("err", oracle.Pass, false), res("raw", oracle.Pass, false)}, oracle.Pass},
		{"sparse read-after-write", []oracle.Result{res("err", oracle.Pass, false), res("raw", oracle.Inconclusive, true), res("acked", oracle.Inconclusive, true)}, oracle.Inconclusive},
		{"not applicable ignored", []oracle.Result{res("err", oracle.Pass, false), res("final", oracle.NotApplicable, false)}, oracle.Pass},
		{"fail wins", []oracle.Result{res("err", oracle.Inconclusive, false), res("raw", oracle.Fail, false)}, oracle.Fail},
		{"non-sparse inconclusive", []oracle.Result{res("err", oracle.Pass, false), res("sql", oracle.Inconclusive, false)}, oracle.Inconclusive},
		{"nothing applicable", []oracle.Result{res("final", oracle.NotApplicable, false)}, oracle.Inconclusive},
		{"no results", nil, oracle.Inconclusive},
	} {
		if got, d := judgeRecovery(c.rs); got != c.want {
			t.Fatalf("%s: got %s (%s), want %s", c.name, got, d, c.want)
		}
	}
}

// RL-FR-23, RL-NFR-06: only an observed failure of the recovery action is a tested FAIL; lab
// infrastructure errors and cancellation are INCONCLUSIVE (never a tested UNSAFE, never PASS).
func TestRecoveryErrorClassification(t *testing.T) {
	for _, c := range []struct {
		err  error
		want oracle.Status
	}{
		{&stepFailure{"reverse x failed"}, oracle.Fail},
		{fmt.Errorf("wrap: %w", &stepFailure{"migration failed"}), oracle.Fail},
		{&unhealthyError{domain.E(domain.CodeInconclusive, "api-old-0 did not become healthy")}, oracle.Fail},
		{domain.E(domain.CodeInternal, "pg_restore failed"), oracle.Inconclusive},
		{domain.E(domain.CodeInconclusive, "docker hiccup"), oracle.Inconclusive},
		{context.Canceled, oracle.Inconclusive},
		{errors.New("exec: docker daemon unreachable"), oracle.Inconclusive},
	} {
		if got := recoveryErrStatus(c.err); got != c.want {
			t.Fatalf("%v: got %s want %s", c.err, got, c.want)
		}
	}
	// A cancelled context during a health wait is not an observed app failure.
	if got := recoveryErrStatus(&unhealthyError{context.Canceled}); got != oracle.Inconclusive {
		t.Fatalf("cancelled health wait: %s", got)
	}
}

func reverseEnv(rollback string) *Env {
	return &Env{
		Registry: &releases.Registry{
			Recipes: map[string]releases.RecipeDecl{"r1": {ID: "r1", Kind: "liquibase"}, "r2": {ID: "r2", Kind: "liquibase"}},
			Adapted: map[string]releases.AdapterOutput{"r1": {SQL: "ALTER TABLE orders ADD COLUMN shipping_status text;", Rollback: rollback}},
		},
		Spec: releases.ReleaseSpec{Migrations: []releases.MigrationRef{{ID: "expand", ApprovedRecipeRef: "r1"}, {ID: "other", ApprovedRecipeRef: "r2"}}},
	}
}

// RL-FR-23: a reverse migration that drops a column the new version wrote is not a lossless
// rollback; only reversals with no destructive effect may count as ROLLBACK_TESTED.
func TestReversalLoss(t *testing.T) {
	prefix := []string{"migrate:expand", "deploy:api", "migrate:other"}
	loss, err := reverseEnv("ALTER TABLE orders DROP COLUMN shipping_status;").reversalLoss(prefix)
	if err != nil || len(loss) != 1 || !strings.Contains(loss[0], "orders.shipping_status") {
		t.Fatalf("drop of a written column not reported: %v %v", loss, err)
	}
	loss, err = reverseEnv("ALTER TABLE orders ALTER COLUMN status DROP DEFAULT;").reversalLoss(prefix)
	if err != nil || len(loss) != 0 {
		t.Fatalf("metadata-only reversal reported as lossy: %v %v", loss, err)
	}
}

// fakeRuntime starts replicas that answer on a local test server.
type fakeRuntime struct {
	lab.Runtime
	host string
	port int
	seq  int
}

func (f *fakeRuntime) StartReplica(_ context.Context, l *lab.Lab, decl string, index int) (*lab.Instance, error) {
	d, _ := l.Decl(decl)
	f.seq++
	in := &lab.Instance{Name: fmt.Sprintf("%s-%d-%d", decl, index, f.seq), Role: "service", Service: d.Service, Version: d.Version,
		Index: index, Host: f.host, Port: f.port}
	l.Instances[in.Name] = in
	return in, nil
}

func (f *fakeRuntime) StopReplica(_ context.Context, l *lab.Lab, in *lab.Instance) error {
	delete(l.Instances, in.Name)
	return nil
}

func topologyEnv(t *testing.T) (*Env, *session) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	p, _ := strconv.Atoi(port)
	rt := &fakeRuntime{host: host, port: p}
	inv := &inventory.Inventory{Services: []inventory.Service{
		{Name: "api", OldImage: "api:1", NewImage: "api:2", OldReplicas: 2},
		{Name: "billing", OldImage: "billing:1", NewImage: "billing:1", OldReplicas: 1},
	}}
	var m lab.Manifest
	for _, svc := range []string{"api", "billing"} {
		for _, v := range []string{"old", "new"} {
			m.Containers = append(m.Containers, lab.ContainerDecl{Name: svc + "-" + v, Service: svc, Version: v, Role: "service", Health: "/"})
		}
	}
	e := &Env{Runtime: rt, Inventory: inv}
	s := &session{env: e, l: &lab.Lab{Manifest: m, Instances: map[string]*lab.Instance{}}, trace: &Trace{}, nextIdx: map[string]int{}}
	return e, s
}

// RL-FR-23: after a restore every service runs exactly its declared old topology; unchanged
// services are not duplicated and no replica keeps a connection terminated by the restore.
func TestRestoreResetsToOldTopology(t *testing.T) {
	e, s := topologyEnv(t)
	ctx := context.Background()
	for _, x := range [][2]string{{"api", "old"}, {"api", "new"}, {"billing", "old"}} {
		if err := s.startReplica(ctx, x[0], x[1]); err != nil {
			t.Fatal(err)
		}
	}
	before := s.l.Replicas("billing", "")[0].Name
	if err := e.stopAllReplicas(ctx, s); err != nil {
		t.Fatal(err)
	}
	if len(s.l.Instances) != 0 {
		t.Fatalf("replicas survived the restore: %v", s.l.Instances)
	}
	if err := e.startOldTopology(ctx, s); err != nil {
		t.Fatal(err)
	}
	if n := len(s.l.Replicas("api", "old")); n != 2 || len(s.l.Replicas("api", "new")) != 0 {
		t.Fatalf("api topology: %d old", n)
	}
	b := s.l.Replicas("billing", "")
	if len(b) != 1 || b[0].Name == before || b[0].Version != "old" {
		t.Fatalf("billing topology: %+v", b)
	}
}

// RL-FR-11, SD-05: the health probe URL always targets the lab instance; a hostile path cannot
// move the host, and a redirect is never followed.
func TestHealthURLStaysOnInstance(t *testing.T) {
	u, err := healthURL("rl-lab-api-old-0", 8080, "/ready?x=1")
	if err != nil || u != "http://rl-lab-api-old-0:8080/ready?x=1" {
		t.Fatalf("%s %v", u, err)
	}
	// The repository path is already URL text: it is sent verbatim, never escaped a second time
	// (a double-escaped probe would miss the endpoint and yield a false RECOVERY_UNSAFE).
	for p, want := range map[string]string{"/a%20b": "http://rl-lab-api-old-0:8080/a%20b", "/ok!": "http://rl-lab-api-old-0:8080/ok!", "/h?a=%2F": "http://rl-lab-api-old-0:8080/h?a=%2F"} {
		if u, err := healthURL("rl-lab-api-old-0", 8080, p); err != nil || u != want {
			t.Fatalf("%s: got %s %v want %s", p, u, err, want)
		}
	}
	for _, p := range []string{"@attacker.example/x", "//evil/x", "http://evil/", `/a\b`, "/a%zz"} {
		if u, err := healthURL("rl-lab-api-old-0", 8080, p); err == nil {
			t.Fatalf("hostile health path %q accepted: %s", p, u)
		}
	}
	hit := false
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer foreign.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL, http.StatusFound)
	}))
	defer redir.Close()
	_, s := topologyEnv(t)
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(redir.URL, "http://"))
	p, _ := strconv.Atoi(port)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = s.waitHealthy(ctx, &lab.Instance{Name: "api-old-0", Service: "api", Version: "old", Host: host, Port: p})
	if err == nil || hit {
		t.Fatalf("redirect followed to a foreign host (hit=%v, err=%v)", hit, err)
	}
}

// RL-FR-23: the restore trial drops declared-lost acks from the ledger so the recovery window
// never reads them (a 404 there is expected, not a lost acknowledged write), and excludes them by
// ledger entry so a new write that reuses a lost id is still checked.
func TestDeclareRestoreLoss(t *testing.T) {
	l := &workload.Ledger{}
	l.Add(workload.Ack{ID: "1", Step: 1, Seq: 0, Action: "create-order"})
	l.Add(workload.Ack{ID: "5", Step: 4, Seq: 2, Action: "create-order"})
	ex, lost := declareRestoreLoss(l, 3)
	if len(lost) != 1 || !strings.Contains(lost[0], "5 (step 4") || len(ex) != 1 {
		t.Fatalf("lost=%v ex=%v", lost, ex)
	}
	if acks := l.Snapshot(); len(acks) != 1 || acks[0].ID != "1" {
		t.Fatalf("declared-lost ack still in the ledger: %+v", acks)
	}
	reqs := workload.Plan(&releases.Workload{Actors: []releases.WorkloadActor{{ID: "a", Target: "api", Actions: []releases.WorkloadAction{
		{ID: "read", Kind: "http", Method: "GET", Path: "/orders/$ledger.id", ExpectStatus: []int{200}},
	}}}, Schedule: releases.WorkloadSchedule{PerStep: 20}}, 1, 1005, workload.PhaseRecovery, nil, l.Snapshot(), 0)
	for _, r := range reqs {
		if r.LedgerRef == "5" {
			t.Fatal("recovery window reads a declared-lost ack")
		}
	}
	reused := workload.Ack{ID: "5", Step: 1005, Seq: 0}
	if ex[reused.Ref()] {
		t.Fatal("a new write reusing a lost id is excluded")
	}
}

// RL-FR-21, RL-FR-23: a recovery window that is only sparse is extended with more deterministic
// traffic (bounded) instead of being reported; failures and non-sparse gaps are never extended.
func TestRecoveryNeedsMoreSamples(t *testing.T) {
	if !needsMoreSamples([]oracle.Result{res("err", oracle.Pass, false), res("raw", oracle.Inconclusive, true)}) {
		t.Fatal("sparse-only window not extended")
	}
	for _, rs := range [][]oracle.Result{
		{res("err", oracle.Pass, false), res("raw", oracle.Pass, false)},
		{res("err", oracle.Fail, false), res("raw", oracle.Inconclusive, true)},
		{res("sql", oracle.Inconclusive, false), res("raw", oracle.Inconclusive, true)},
	} {
		if needsMoreSamples(rs) {
			t.Fatalf("extended %+v", rs)
		}
	}
	// Across rounds, an invariant that passed once and was sparse otherwise is evaluated.
	rs := []oracle.Result{res("err", oracle.Pass, false), res("raw", oracle.Inconclusive, true), res("err", oracle.Pass, false), res("raw", oracle.Pass, false)}
	if st, d := judgeRecovery(rs); st != oracle.Pass || needsMoreSamples(rs) {
		t.Fatalf("%s %s", st, d)
	}
}

// RL-FR-23: recovery windows plan their $ledger reads from writes acknowledged before the
// recovery (by the versions under test), never from writes made during the recovery itself, so a
// passing read-after-write check shows the recovered topology reads what the new version wrote.
func TestRecoveryPlanLedgerUsesPreRecoveryWrites(t *testing.T) {
	acks := []workload.Ack{
		{ID: "1", Step: 0, Version: "old"}, {ID: "2", Step: 3, Version: "new"},
		{ID: "3", Step: 1003, Version: "old"}, {ID: "4", Step: 2003, Version: "old"},
	}
	got := planLedger(acks, 3, true)
	if len(got) != 2 || got[0].ID != "1" || got[1].ID != "2" {
		t.Fatalf("recovery window plans reads of recovery-time writes: %+v", got)
	}
	if got := planLedger(acks, 3, false); len(got) != 4 {
		t.Fatalf("main-run window ledger filtered: %+v", got)
	}
}

// RL-FR-21, RL-FR-23: extended recovery rounds stop at the first FAIL, at a non-sparse gap and on
// cancellation, and run at most maxRecoveryExtraRounds extra rounds; sparse-only stays INCONCLUSIVE.
func TestRecoveryWindowRounds(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		rounds [][]oracle.Result
		want   oracle.Status
		ran    int
	}{
		{"pass at once", [][]oracle.Result{{res("raw", oracle.Pass, false)}}, oracle.Pass, 1},
		{"sparse then pass", [][]oracle.Result{{res("raw", oracle.Inconclusive, true)}, {res("raw", oracle.Pass, false)}}, oracle.Pass, 2},
		{"fail stops", [][]oracle.Result{{res("raw", oracle.Inconclusive, true)}, {res("raw", oracle.Fail, false)}, {res("raw", oracle.Pass, false)}}, oracle.Fail, 2},
		{"non-sparse gap stops", [][]oracle.Result{{res("sql", oracle.Inconclusive, false), res("raw", oracle.Inconclusive, true)}}, oracle.Inconclusive, 1},
		{"always sparse", [][]oracle.Result{{res("raw", oracle.Inconclusive, true)}, {res("raw", oracle.Inconclusive, true)}, {res("raw", oracle.Inconclusive, true)}, {res("raw", oracle.Inconclusive, true)}, {res("raw", oracle.Pass, false)}}, oracle.Inconclusive, 1 + maxRecoveryExtraRounds},
	} {
		ran := 0
		st, d := recoveryRounds(ctx, func(round int) []oracle.Result {
			if round != ran {
				t.Fatalf("%s: round %d out of order", c.name, round)
			}
			ran++
			return c.rounds[round]
		})
		if st != c.want || ran != c.ran {
			t.Fatalf("%s: got %s (%s) after %d rounds, want %s after %d", c.name, st, d, ran, c.want, c.ran)
		}
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	ran := 0
	if st, _ := recoveryRounds(cctx, func(int) []oracle.Result { ran++; return []oracle.Result{res("raw", oracle.Inconclusive, true)} }); st == oracle.Pass || ran != 1 {
		t.Fatalf("cancelled extension: %s after %d rounds", st, ran)
	}
}

// failingUp is a lab runtime whose labs never come up (infrastructure failure).
type failingUp struct {
	lab.Runtime
	ups []string
}

func (f *failingUp) Up(_ context.Context, m lab.Manifest) (*lab.Lab, error) {
	f.ups = append(f.ups, m.LabID)
	return nil, errors.New("docker daemon unreachable")
}

// RL-FR-22, RL-FR-23, RL-NFR-06: the recovery ladder never runs a destructive reverse script as a
// rollback candidate (the reverse trial is INCONCLUSIVE, never ROLLBACK_TESTED), and lab
// infrastructure failures yield INCONCLUSIVE trials with the infra error recorded, so the verdict
// is RECOVERY_UNKNOWN, never a tested result and never RECOVERY_UNSAFE.
func TestRecoveryLadderDestructiveReverseAndInfraErrors(t *testing.T) {
	for _, down := range []string{
		"ALTER TABLE orders DROP COLUMN shipping_status;",
		"ALTER TABLE orders ADD COLUMN x int, DROP COLUMN shipping_status;",
		"INSERT INTO orders (id) VALUES (1) ON CONFLICT (id) DO UPDATE SET status = 'x';",
	} {
		e := reverseEnv(down)
		rt := &failingUp{}
		e.Runtime, e.Inventory = rt, &inventory.Inventory{Services: []inventory.Service{{Name: "api", OldImage: "api:1", NewImage: "api:2", OldReplicas: 1}}}
		rec := e.TestRecovery(context.Background(), RecoveryInput{
			Actions: []string{"migrate:expand", "deploy:api", "migrate:other"}, AfterSteps: 2, ModelRollbackSafe: true, LabPrefix: "t",
		})
		if rec.Verdict != domain.RecoveryUnknown {
			t.Fatalf("%s: verdict %s: %+v", down, rec.Verdict, rec.Trials)
		}
		for _, id := range rt.ups {
			if strings.HasSuffix(id, "-rev") {
				t.Fatalf("%s: destructive reverse script was run as a rollback candidate", down)
			}
		}
		methods := map[string]Trial{}
		for _, tr := range rec.Trials {
			methods[tr.Method] = tr
			if tr.Status == oracle.Pass || tr.Status == oracle.Fail {
				t.Fatalf("%s: %s trial is %s without an observation", down, tr.Method, tr.Status)
			}
		}
		if rv, ok := methods["reverse"]; !ok || rv.Status != oracle.Inconclusive || !strings.Contains(rv.Detail, "not a lossless reversal") {
			t.Fatalf("%s: reverse trial %+v", down, rv)
		}
		for _, m := range []string{"rollback", "restore"} {
			if tr := methods[m]; tr.Trace == nil || tr.Trace.InfraError == "" {
				t.Fatalf("%s: %s trial does not record the infra error: %+v", down, m, tr)
			}
		}
	}
}
