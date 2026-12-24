package metrics

import (
	"sync"
	"time"
)

// DefaultProjectLabels bounds the distinct project label values per process.
const DefaultProjectLabels = 100

// QueueSample is the queue state of one project at scrape time.
type QueueSample struct {
	Project    string
	Queued     int           // QUEUED campaigns without a live lease (waiting for a worker)
	Running    int           // campaigns holding a live worker lease
	OldestWait time.Duration // how long the oldest queued campaign has waited (0: none queued)
}

// Campaign holds the campaign engine's instruments (RL-NFR-08 fair queue and overload, RL-NFR-10
// leases, RL-NFR-01 budgets, §13 alerts). A nil *Campaign is a no-op.
type Campaign struct {
	projects *Limiter

	queueWait         *HistogramVec
	admissionRejected *CounterVec
	queueLimit        *GaugeVec
	finished          *CounterVec
	budgetExhausted   *CounterVec
	budgetUsed        *HistogramVec
	leaseAcquired     *CounterVec
	leaseExpired      *CounterVec
	leaseSteals       *CounterVec
	leaseLost         *CounterVec
	poisoned          *CounterVec
	integrity         *CounterVec
	requestsShed      *CounterVec

	mu        sync.Mutex
	queueFunc func() []QueueSample
}

// Lease acquisition reasons.
const (
	LeaseQueued          = "queued"           // a campaign that waited in the queue
	LeaseRequeueExpired  = "requeue_expired"  // a campaign whose worker died (expired lease)
	LeaseRequeueReleased = "requeue_released" // a campaign released by a graceful worker shutdown
)

// Load-shedding reasons (rolloutlab_requests_shed_total, RL-NFR-08).
const (
	ShedInFlight    = "in_flight_limit"   // the API was serving its maximum of concurrent requests
	ShedGlobalQueue = "global_queue_full" // the campaign backlog of all projects was at its limit
)

// Budget resources.
const (
	ResourceWallClock    = "wall_clock"
	ResourceParallelLabs = "parallel_labs"
)

// NewCampaign registers the campaign instruments on r; projectLabels bounds the project label
// (0: DefaultProjectLabels).
func NewCampaign(r *Registry, projectLabels int) *Campaign {
	if projectLabels <= 0 {
		projectLabels = DefaultProjectLabels
	}
	m := &Campaign{projects: NewLimiter(projectLabels)}
	m.queueWait = r.Histogram("rolloutlab_queue_wait_seconds", "Time a campaign waited in QUEUED before a worker leased it.",
		[]float64{1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600}, "project")
	m.admissionRejected = r.Counter("rolloutlab_admission_rejected_total", "Campaign submissions refused with RESOURCE_LIMIT (HTTP 429) because the project backlog is full.", "project", "reason")
	m.queueLimit = r.Gauge("rolloutlab_admission_queue_limit", "Per-project backlog limit (queued campaigns) enforced at submission.")
	m.finished = r.Counter("rolloutlab_campaigns_finished_total", "Campaigns that reached a terminal state.", "project", "state")
	m.budgetExhausted = r.Counter("rolloutlab_budget_exhausted_total", "Campaign budget exhaustions by resource (wall_clock ends the campaign BUDGET_EXHAUSTED; parallel_labs: no lab slot became free).", "project", "resource")
	m.budgetUsed = r.Histogram("rolloutlab_campaign_budget_used_ratio", "Share of a campaign's budget used when it ended (1 = all of it).",
		[]float64{0.1, 0.25, 0.5, 0.75, 0.9, 1}, "resource")
	m.leaseAcquired = r.Counter("rolloutlab_lease_acquired_total", "Campaign leases taken by this worker.", "reason")
	m.leaseExpired = r.Counter("rolloutlab_lease_expired_total", "Expired leases of crashed workers found when claiming (each counts toward the poison cap).")
	m.leaseSteals = r.Counter("rolloutlab_lease_steals_total", "Leases taken over from another worker after that worker's lease expired.")
	m.leaseLost = r.Counter("rolloutlab_lease_lost_total", "Runs of this worker cancelled because their lease was lost to another worker or attempt.")
	m.poisoned = r.Counter("rolloutlab_campaigns_poisoned_total", "Campaigns failed as INFRA_ERROR after their worker lease expired too often.")
	m.integrity = r.Counter("rolloutlab_artifact_integrity_failures_total", "Artifact store reads whose content no longer matched its digest (corruption).", "op")
	m.requestsShed = r.Counter("rolloutlab_requests_shed_total", "Requests refused by load shedding with HTTP 503 and Retry-After (in_flight_limit: the API was at its concurrent request limit; global_queue_full: the campaign backlog of all projects was full).", "reason")
	// Series that alerts read with increase() exist from the first scrape, so a first failure counts.
	m.integrity.Add(0, "get")
	for _, reason := range []string{ShedInFlight, ShedGlobalQueue} {
		m.requestsShed.Add(0, reason)
	}
	for _, reason := range []string{LeaseQueued, LeaseRequeueExpired, LeaseRequeueReleased} {
		m.leaseAcquired.Add(0, reason)
	}
	r.Collect("rolloutlab_queue_depth", "QUEUED campaigns per project waiting for a worker.", TypeGauge, []string{"project"},
		func() []Sample {
			return m.queueSamples(func(q QueueSample) float64 { return float64(q.Queued) }, false)
		})
	r.Collect("rolloutlab_campaigns_running", "Campaigns per project holding a live worker lease.", TypeGauge, []string{"project"},
		func() []Sample {
			return m.queueSamples(func(q QueueSample) float64 { return float64(q.Running) }, false)
		})
	r.Collect("rolloutlab_queue_oldest_wait_seconds", "Age of the oldest queued campaign per project (starvation signal).", TypeGauge, []string{"project"},
		func() []Sample {
			return m.queueSamples(func(q QueueSample) float64 { return q.OldestWait.Seconds() }, true)
		})
	return m
}

func (m *Campaign) project(p string) string { return m.projects.Value(p) }

// queueSamples reads the queue collector and folds projects beyond the label bound into Overflow
// (sum, or max when useMax).
func (m *Campaign) queueSamples(v func(QueueSample) float64, useMax bool) []Sample {
	m.mu.Lock()
	fn := m.queueFunc
	m.mu.Unlock()
	if fn == nil {
		return nil
	}
	agg := map[string]float64{}
	order := []string{}
	for _, q := range fn() {
		p := m.project(q.Project)
		cur, ok := agg[p]
		if !ok {
			order = append(order, p)
		}
		x := v(q)
		switch {
		case !ok:
			agg[p] = x
		case useMax:
			agg[p] = max(cur, x)
		default:
			agg[p] = cur + x
		}
	}
	out := make([]Sample, 0, len(order))
	for _, p := range order {
		out = append(out, Sample{Labels: []string{p}, Value: agg[p]})
	}
	return out
}

func (m *Campaign) QueueWait(project string, d time.Duration) {
	if m != nil {
		m.queueWait.Observe(max(d, 0).Seconds(), m.project(project))
	}
}

func (m *Campaign) AdmissionRejected(project, reason string) {
	if m != nil {
		m.admissionRejected.Inc(m.project(project), reason)
	}
}

func (m *Campaign) SetQueueLimit(n int) {
	if m != nil {
		m.queueLimit.Set(float64(n))
	}
}

func (m *Campaign) Finished(project, state string) {
	if m != nil {
		m.finished.Inc(m.project(project), state)
	}
}

func (m *Campaign) BudgetExhausted(project, resource string) {
	if m != nil {
		m.budgetExhausted.Inc(m.project(project), resource)
	}
}

func (m *Campaign) BudgetUsed(resource string, ratio float64) {
	if m != nil && ratio >= 0 {
		m.budgetUsed.Observe(ratio, resource)
	}
}

func (m *Campaign) LeaseAcquired(reason string) {
	if m != nil {
		m.leaseAcquired.Inc(reason)
	}
}

func (m *Campaign) LeaseExpired() {
	if m != nil {
		m.leaseExpired.Inc()
	}
}

func (m *Campaign) LeaseStolen() {
	if m != nil {
		m.leaseSteals.Inc()
	}
}

func (m *Campaign) LeaseLost() {
	if m != nil {
		m.leaseLost.Inc()
	}
}

func (m *Campaign) Poisoned() {
	if m != nil {
		m.poisoned.Inc()
	}
}

// RequestShed counts a request refused by load shedding (ShedInFlight or ShedGlobalQueue).
func (m *Campaign) RequestShed(reason string) {
	if m != nil {
		m.requestsShed.Inc(reason)
	}
}

// ArtifactIntegrityFailure counts a CAS read whose content did not match its digest.
func (m *Campaign) ArtifactIntegrityFailure(op string) {
	if m != nil {
		m.integrity.Inc(op)
	}
}

// CollectQueue sets the function read at every scrape for the queue gauges (nil: no queue gauges).
func (m *Campaign) CollectQueue(fn func() []QueueSample) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.queueFunc = fn
	m.mu.Unlock()
}
