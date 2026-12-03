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
