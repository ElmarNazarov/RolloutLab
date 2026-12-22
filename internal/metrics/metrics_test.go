package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func text(t *testing.T, r *Registry) string {
	t.Helper()
	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// RL-NFR-08, §13: the exposition is the Prometheus text format 0.0.4: HELP and TYPE lines, sorted
// series, escaped label values and cumulative histogram buckets with _sum and _count.
func TestExpositionFormat(t *testing.T) {
	r := NewRegistry()
	c := r.Counter("rl_test_total", "A counter.", "project")
	c.Inc("b")
	c.Add(2, "a")
	g := r.Gauge("rl_test_gauge", "A gauge.")
	g.Set(1.5)
	h := r.Histogram("rl_test_seconds", "A histogram.", []float64{1, 5}, "project")
	h.Observe(0.5, "a")
	h.Observe(3, "a")
	h.Observe(9, "a")
	r.Collect("rl_test_func", "Collected at scrape.", TypeGauge, []string{"project"}, func() []Sample {
		return []Sample{{Labels: []string{"x\"y\n"}, Value: 7}}
	})
	got := text(t, r)
	want := `# HELP rl_test_func Collected at scrape.
# TYPE rl_test_func gauge
rl_test_func{project="x\"y\n"} 7
# HELP rl_test_gauge A gauge.
# TYPE rl_test_gauge gauge
rl_test_gauge 1.5
# HELP rl_test_seconds A histogram.
# TYPE rl_test_seconds histogram
rl_test_seconds_bucket{project="a",le="1"} 1
rl_test_seconds_bucket{project="a",le="5"} 2
rl_test_seconds_bucket{project="a",le="+Inf"} 3
rl_test_seconds_sum{project="a"} 12.5
rl_test_seconds_count{project="a"} 3
# HELP rl_test_total A counter.
# TYPE rl_test_total counter
rl_test_total{project="a"} 2
rl_test_total{project="b"} 1
`
	if got != want {
		t.Fatalf("exposition:\n%s\nwant:\n%s", got, want)
	}
}

// Families registered without samples still print HELP and TYPE, and an unlabelled counter starts
// at 0, so alert expressions over increase() see a series from the first scrape.
func TestUnlabelledCounterStartsAtZero(t *testing.T) {
	r := NewRegistry()
	r.Counter("rl_zero_total", "Zero.")
	if got := text(t, r); !strings.Contains(got, "rl_zero_total 0\n") {
		t.Fatalf("missing zero sample:\n%s", got)
	}
}

// Label cardinality is bounded (§17.3 "no unbounded labels"): beyond the limit every new value
// maps to the overflow value; known values keep their own series.
func TestLimiterBoundsCardinality(t *testing.T) {
	l := NewLimiter(2)
	if l.Value("a") != "a" || l.Value("b") != "b" {
		t.Fatal("values under the limit must be kept")
	}
	if got := l.Value("c"); got != Overflow {
		t.Fatalf("third value %q, want %q", got, Overflow)
	}
	if l.Value("a") != "a" {
		t.Fatal("a known value must keep its series")
	}
	if l.Value("") != "unknown" {
		t.Fatal("an empty value must not become an empty label")
	}
	long := strings.Repeat("x", 200)
	if got := NewLimiter(5).Value(long); len(got) > MaxLabelLength {
		t.Fatalf("label value of %d bytes", len(got))
	}
}

func TestWrongLabelCountPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()
	NewRegistry().Counter("rl_x_total", "x", "a").Inc()
}

func TestDuplicateFamilyPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()
	r := NewRegistry()
	r.Counter("rl_x_total", "x")
	r.Gauge("rl_x_total", "x")
}

func TestHandler(t *testing.T) {
	r := NewRegistry()
	r.Counter("rl_h_total", "h").Inc()
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "rl_h_total 1") {
		t.Fatal(rec.Body.String())
	}
	rec = httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/metrics", nil))
	if rec.Code != 405 {
		t.Fatalf("POST %d", rec.Code)
	}
}

// A nil *Campaign is a no-op so engines built without metrics (tests, CLI one-shots) need no checks.
func TestNilCampaignIsNoop(t *testing.T) {
	var m *Campaign
	m.QueueWait("p", time.Second)
	m.AdmissionRejected("p", "queue_full")
	m.Finished("p", "COMPLETED")
	m.BudgetExhausted("p", "wall_clock")
	m.BudgetUsed("wall_clock", 0.5)
	m.LeaseAcquired("queued")
	m.LeaseExpired()
	m.LeaseStolen()
	m.LeaseLost()
	m.Poisoned()
	m.ArtifactIntegrityFailure("get")
	m.SetQueueLimit(3)
	m.CollectQueue(nil)
}

func TestCampaignInstruments(t *testing.T) {
	r := NewRegistry()
	m := NewCampaign(r, 1)
	m.QueueWait("alpha", 2*time.Second)
	m.QueueWait("beta", time.Second) // over the project limit
	m.AdmissionRejected("alpha", "queue_full")
	m.Finished("alpha", "BUDGET_EXHAUSTED")
	m.BudgetExhausted("alpha", "wall_clock")
	m.BudgetUsed("wall_clock", 1.2)
	m.LeaseAcquired("requeue_expired")
	m.LeaseExpired()
	m.LeaseStolen()
	m.LeaseLost()
	m.Poisoned()
	m.ArtifactIntegrityFailure("get")
	m.SetQueueLimit(20)
	m.CollectQueue(func() []QueueSample {
		return []QueueSample{{Project: "alpha", Queued: 3, Running: 1, OldestWait: 90 * time.Second}}
	})
	got := text(t, r)
	for _, want := range []string{
		`rolloutlab_queue_wait_seconds_count{project="alpha"} 1`,
		`rolloutlab_queue_wait_seconds_count{project="` + Overflow + `"} 1`,
		`rolloutlab_admission_rejected_total{project="alpha",reason="queue_full"} 1`,
		`rolloutlab_campaigns_finished_total{project="alpha",state="BUDGET_EXHAUSTED"} 1`,
		`rolloutlab_budget_exhausted_total{project="alpha",resource="wall_clock"} 1`,
		`rolloutlab_campaign_budget_used_ratio_bucket{resource="wall_clock",le="+Inf"} 1`,
		`rolloutlab_lease_acquired_total{reason="requeue_expired"} 1`,
		"rolloutlab_lease_expired_total 1",
		"rolloutlab_lease_steals_total 1",
		"rolloutlab_lease_lost_total 1",
		"rolloutlab_campaigns_poisoned_total 1",
		`rolloutlab_artifact_integrity_failures_total{op="get"} 1`,
		"rolloutlab_admission_queue_limit 20",
		`rolloutlab_queue_depth{project="alpha"} 3`,
		`rolloutlab_campaigns_running{project="alpha"} 1`,
		`rolloutlab_queue_oldest_wait_seconds{project="alpha"} 90`,
	} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("missing %s", want)
		}
	}
	if t.Failed() {
		t.Log(got)
	}
}
