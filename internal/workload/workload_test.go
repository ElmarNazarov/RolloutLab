package workload

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/schemas"
)

func load(t *testing.T) *releases.Workload {
	t.Helper()
	b, err := os.ReadFile("../../examples/warehouse/workloads/warehouse-flow-v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var w releases.Workload
	if err := releases.Decode(b, schemas.Workload, &w); err != nil {
		t.Fatal(err)
	}
	return &w
}

// fakeAPI emulates the warehouse API; lose=true drops every write (to prove detection).
func fakeAPI(version string, lose bool) *httptest.Server {
	var mu sync.Mutex
	rows := map[int]map[string]any{}
	next := 1
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "POST" && r.URL.Path == "/orders":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			if q, _ := in["qty"].(float64); q <= 0 {
				w.WriteHeader(422)
				return
			}
			id := next
			next++
			if !lose {
				rows[id] = in
			}
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "sku": in["sku"], "qty": in["qty"], "version": version})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/orders/"):
			id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/orders/"))
			row, ok := rows[id]
			if !ok {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "sku": row["sku"], "qty": row["qty"], "version": version})
		default:
			w.WriteHeader(500)
		}
	}))
}

// RL-FR-18, RL-T-17: identical seed => identical schedule; each version receives traffic.
func TestPlanDeterministic(t *testing.T) {
	w := load(t)
	vers := map[string][]string{"api": {"new", "old"}}
	a := Plan(w, 7, 2, PhaseMixed, vers, nil, 0)
	b := Plan(w, 7, 2, PhaseMixed, vers, nil, 0)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("plan not deterministic")
	}
	per := map[string]int{}
	for _, r := range a {
		per[r.Version]++
	}
	if per["old"] < 3 || per["new"] < 3 {
		t.Fatalf("version-directed traffic: %v", per)
	}
	if c := Plan(w, 8, 2, PhaseMixed, vers, nil, 0); reflect.DeepEqual(a, c) {
		t.Fatal("seed ignored")
	}
}

func run(t *testing.T, lose bool) (map[string]int, *Ledger) {
	w := load(t)
	srv := fakeAPI("old", lose)
	defer srv.Close()
	ledger := &Ledger{}
	r := NewRunner(w, func(svc, ver string) []Target {
		return []Target{{Service: svc, Version: "old", Replica: "api-old-0", BaseURL: srv.URL}}
	}, ledger)
	r.MaxRPS = 0
	classes := map[string]int{}
	for step := 0; step < 4; step++ {
		for _, o := range r.Run(context.Background(), Plan(w, 1, step, PhaseBaseline, map[string][]string{"api": {"old"}}, ledger.Snapshot(), 0)) {
			classes[o.Class]++
		}
	}
	return classes, ledger
}

func TestRunnerClassifies(t *testing.T) {
	classes, ledger := run(t, false)
	if classes[OK] == 0 || classes[ServerError] != 0 || classes[LostAck] != 0 || classes[Mismatch] != 0 || len(ledger.Acks) == 0 {
		t.Fatalf("classes %v acks %d", classes, len(ledger.Acks))
	}
	lost, _ := run(t, true)
	if lost[LostAck] == 0 {
		t.Fatalf("lost writes not detected: %v", lost)
	}
}

// RL-FR-18: the schedule depends on seed and step only, not on the order in which concurrent
// requests appended their acks to the ledger.
func TestPlanIndependentOfLedgerOrder(t *testing.T) {
	w := load(t)
	var acks []Ack
	for i := 0; i < 9; i++ {
		acks = append(acks, Ack{ID: strconv.Itoa(100 + i), Step: i / 3, Seq: i % 3, Fields: map[string]any{"sku": "sku-1", "qty": i}})
	}
	rev := append([]Ack(nil), acks...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	vers := map[string][]string{"api": {"old"}}
	a := Plan(w, 5, 3, PhaseTransition, vers, acks, 0)
	b := Plan(w, 5, 3, PhaseTransition, vers, rev, 0)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("plan depends on ledger append order")
	}
}

// RL-FR-18, RL-FR-21: a later non-ledger template segment must not clear the ledger reference.
func TestLedgerRefSurvivesLaterSegments(t *testing.T) {
	w := &releases.Workload{Actors: []releases.WorkloadActor{{ID: "a", Target: "api", Actions: []releases.WorkloadAction{
		{ID: "read-item", Kind: "http", Method: "GET", Path: "/orders/$ledger.id/items/$pick:x|y", ExpectStatus: []int{200}},
	}}}, Schedule: releases.WorkloadSchedule{PerStep: 4}}
	reqs := Plan(w, 1, 1, PhaseTransition, nil, []Ack{{ID: "42"}}, 0)
	for _, r := range reqs {
		if r.LedgerRef != "42" || !strings.HasPrefix(r.Path, "/orders/42/items/") {
			t.Fatalf("ledger reference lost: %+v", r)
		}
	}
}

// RL-FR-23: the ledger lookup for an id returns the most recent ack (ids can be reused after a
// restore rewinds a sequence), and declared-lost acks can be dropped by ledger entry.
func TestLedgerLatestAndDrop(t *testing.T) {
	l := &Ledger{}
	l.Add(Ack{ID: "7", Step: 4, Fields: map[string]any{"sku": "old"}})
	l.Add(Ack{ID: "7", Step: 1005, Fields: map[string]any{"sku": "new"}})
	if a, _ := l.Get("7"); a.Fields["sku"] != "new" {
		t.Fatalf("Get returned a stale ack: %+v", a)
	}
	dropped := l.Drop(func(a Ack) bool { return a.Step == 4 })
	if len(dropped) != 1 || len(l.Snapshot()) != 1 || l.Snapshot()[0].Step != 1005 {
		t.Fatalf("drop: %+v / %+v", dropped, l.Snapshot())
	}
}

// RL-FR-12, SD-05: the runner never follows a redirect out of the lab; a 3xx is the observed outcome.
func TestRunnerDoesNotFollowRedirects(t *testing.T) {
	hit := false
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer foreign.Close()
	lab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, foreign.URL+"/x", http.StatusFound)
	}))
	defer lab.Close()
	w := &releases.Workload{Actors: []releases.WorkloadActor{{ID: "a", Target: "api", Actions: []releases.WorkloadAction{
		{ID: "get", Kind: "http", Method: "GET", Path: "/", ExpectStatus: []int{200}},
	}}}, Schedule: releases.WorkloadSchedule{PerStep: 1}}
	r := NewRunner(w, func(svc, ver string) []Target {
		return []Target{{Service: svc, Version: "old", Replica: "api-old-0", BaseURL: lab.URL}}
	}, &Ledger{})
	o := r.Run(context.Background(), Plan(w, 1, 0, PhaseBaseline, nil, nil, 0))
	if hit || o[0].Status != http.StatusFound || o[0].Class != Unexpected {
		t.Fatalf("redirect followed (hit=%v): %+v", hit, o[0])
	}
	if c := NewLabClient(time.Second, nil); c.CheckRedirect == nil {
		t.Fatal("lab client follows redirects")
	}
}

// SD-05: lab traffic never goes through an environment proxy and never dials a host that is not a
// lab instance the caller allowed, so a proxy cannot fabricate observed responses.
func TestLabClientIgnoresProxyAndDialsOnlyLabHosts(t *testing.T) {
	proxyHit := false
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxyHit = true }))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	foreignHit := false
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { foreignHit = true }))
	defer foreign.Close()
	lab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer lab.Close()

	hosts := &LabHosts{}
	hosts.Allow(lab.URL)
	c := NewLabClient(time.Second, hosts)
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatalf("lab client must use its own transport without a proxy: %#v", c.Transport)
	}
	if resp, err := c.Get(lab.URL + "/"); err != nil {
		t.Fatalf("allowed lab host refused: %v", err)
	} else {
		resp.Body.Close()
	}
	if resp, err := c.Get(foreign.URL + "/"); err == nil {
		resp.Body.Close()
		t.Fatal("lab client dialled a host that is not an allowed lab instance")
	}
	if resp, err := NewLabClient(time.Second, nil).Get(lab.URL + "/"); err == nil {
		resp.Body.Close()
		t.Fatal("lab client with no allowed hosts dialled a host")
	}
	if proxyHit || foreignHit {
		t.Fatalf("traffic left the lab: proxy=%v foreign=%v", proxyHit, foreignHit)
	}
}

// SD-05: a workload path cannot re-point the request at another host through URL userinfo.
func TestRunnerRefusesPathThatChangesHost(t *testing.T) {
	foreignHit := false
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { foreignHit = true }))
	defer foreign.Close()
	lab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer lab.Close()
	w := &releases.Workload{Actors: []releases.WorkloadActor{{ID: "a", Target: "api", Actions: []releases.WorkloadAction{
		{ID: "get", Kind: "http", Method: "GET", Path: "@" + strings.TrimPrefix(foreign.URL, "http://") + "/", ExpectStatus: []int{200}},
	}}}, Schedule: releases.WorkloadSchedule{PerStep: 1}}
	r := NewRunner(w, func(svc, ver string) []Target {
		return []Target{{Service: svc, Version: "old", Replica: "api-old-0", BaseURL: lab.URL}}
	}, &Ledger{})
	o := r.Run(context.Background(), Plan(w, 1, 0, PhaseBaseline, nil, nil, 0))
	if foreignHit || len(o) != 1 || o[0].Class == OK {
		t.Fatalf("request left the lab (hit=%v): %+v", foreignHit, o)
	}
}

// RL-FR-19: RunHooked starts the hook once the given number of requests completed, keeps running the
// rest meanwhile, waits for the hook, and stamps each outcome with its completion time.
func TestRunHookedMidWindow(t *testing.T) {
	r := &Runner{Concurrency: 1}
	reqs := make([]Request, 10)
	for i := range reqs {
		reqs[i] = Request{Seq: i, Kind: "skip"}
	}
	var hookAt time.Time
	outs := r.RunHooked(context.Background(), reqs, 5, func(context.Context) {
		hookAt = time.Now()
		time.Sleep(20 * time.Millisecond)
	})
	if hookAt.IsZero() {
		t.Fatal("hook did not run")
	}
	before := 0
	for _, o := range outs {
		if o.Done.IsZero() {
			t.Fatalf("outcome %d without completion time", o.Seq)
		}
		if !o.Done.After(hookAt) {
			before++
		}
	}
	if before < 5 {
		t.Fatalf("hook started after %d of 10 requests, want at least 5", before)
	}
	fired := 0
	r.RunHooked(context.Background(), nil, 3, func(context.Context) { fired++ })
	r.RunHooked(context.Background(), reqs, 99, func(context.Context) { fired++ })
	if fired != 2 {
		t.Fatalf("hook must fire once per run, also with no requests or after past the end: %d", fired)
	}
	if outs := r.Run(context.Background(), reqs[:2]); len(outs) != 2 || outs[1].Class != Skipped {
		t.Fatalf("run without hook: %+v", outs)
	}
}
