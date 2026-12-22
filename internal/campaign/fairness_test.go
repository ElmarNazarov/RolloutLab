package campaign

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/metrics"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// addProject stores a project record so ListAllProjects (and claim) see it.
func addProject(t *testing.T, e *Engine, id string) {
	t.Helper()
	rec, _ := storage.NewRecord(storage.KindProject, id, id, map[string]string{"name": id})
	rec.Project = id
	if err := e.Store.Put(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

// putCampaignIn stores a campaign of the given project; queuedAt (when set) is its last
// transition into QUEUED.
func putCampaignIn(t *testing.T, e *Engine, project string, c *Campaign, queuedAt time.Time) *Campaign {
	t.Helper()
	c.ID = domain.NewID("cmp")
	c.Project = project
	c.Attempt = max(c.Attempt, 1)
	c.History = []Transition{}
	if !queuedAt.IsZero() {
		c.History = append(c.History, Transition{From: domain.StateValidating, To: domain.StateQueued, At: queuedAt, Reason: "inputs valid"})
	}
	c.CreatedAt, c.UpdatedAt = domain.Now(), domain.Now()
	rec, err := storage.NewRecord(storage.KindCampaign, project, c.ID, c)
	if err != nil {
		t.Fatal(err)
	}
	rec.Status, rec.Parent = string(c.State), c.Release
	if err := e.Store.Put(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return c
}

func campaignCount(t *testing.T, e *Engine) int {
	t.Helper()
	recs, err := e.listAll(context.Background(), storage.KindCampaign, testProject, "")
	if err != nil {
		t.Fatal(err)
	}
	return len(recs)
}

func asDomainError(err error, de **domain.Error) bool { return errors.As(err, de) }

func budgetWall(s int) policy.Budget { return policy.Budget{MaxWallSeconds: s} }

func metricsText(t *testing.T, r *metrics.Registry) string {
	t.Helper()
	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// RL-NFR-08: the claim order is fair across projects, not alphabetical. A project with fewer running
// campaigns goes first even when another project's queued campaign is older.
func TestClaimPrefersProjectWithFewerRunning(t *testing.T) {
	e := bareEngine(t)
	addProject(t, e, "a-busy")
	addProject(t, e, "b-idle")
	now := domain.Now()
	putCampaignIn(t, e, "a-busy", &Campaign{Release: "r", State: domain.StateRehearsing, Mode: "model",
		Lease: &Lease{Worker: "other", Until: now.Add(time.Minute)}}, time.Time{})
	putCampaignIn(t, e, "a-busy", &Campaign{Release: "r", State: domain.StateQueued, Mode: "model"}, now.Add(-time.Hour))
	idle := putCampaignIn(t, e, "b-idle", &Campaign{Release: "r", State: domain.StateQueued, Mode: "model"}, now.Add(-time.Second))
	got, err := e.claim(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ID != idle.ID {
		t.Fatalf("claimed %+v, want the idle project's campaign %s", got, idle.ID)
	}
}

// RL-NFR-08: between projects with the same running count, the one whose oldest queued campaign
// waited longest goes first; inside a project the queue is FIFO by queue entry time.
func TestClaimOldestWaitingFirst(t *testing.T) {
	e := bareEngine(t)
	addProject(t, e, "a-new")
	addProject(t, e, "b-old")
	now := domain.Now()
	putCampaignIn(t, e, "a-new", &Campaign{Release: "r", State: domain.StateQueued, Mode: "model"}, now.Add(-time.Second))
	young := putCampaignIn(t, e, "b-old", &Campaign{Release: "r", State: domain.StateQueued, Mode: "model"}, now.Add(-time.Minute))
	old := putCampaignIn(t, e, "b-old", &Campaign{Release: "r", State: domain.StateQueued, Mode: "model"}, now.Add(-time.Hour))
	got, err := e.claim(context.Background(), nil)
	if err != nil || got == nil || got.ID != old.ID {
		t.Fatalf("first claim %+v err %v, want %s", got, err, old.ID)
	}
	// b-old now runs one campaign, a-new none: a-new goes next even though b-old still waits longer.
	got, err = e.claim(context.Background(), nil)
	if err != nil || got == nil || got.Project != "a-new" {
		t.Fatalf("second claim %+v err %v, want project a-new", got, err)
	}
	got, err = e.claim(context.Background(), nil)
	if err != nil || got == nil || got.ID != young.ID {
		t.Fatalf("third claim %+v err %v, want %s", got, err, young.ID)
	}
}

// RL-NFR-08: with nothing running (a single worker between campaigns) projects are served round
// robin: the least recently served project goes first even when another project waits longer.
func TestClaimRoundRobinWithoutRunning(t *testing.T) {
	e := bareEngine(t)
	addProject(t, e, "a-heavy")
	addProject(t, e, "b-light")
	now := domain.Now()
	var heavy []*Campaign
	for i := range 3 {
		heavy = append(heavy, putCampaignIn(t, e, "a-heavy", &Campaign{Release: "r", State: domain.StateQueued, Mode: "model"}, now.Add(-time.Hour+time.Duration(i)*time.Second)))
	}
	light := putCampaignIn(t, e, "b-light", &Campaign{Release: "r", State: domain.StateQueued, Mode: "model"}, now.Add(-time.Minute))
	ctx := context.Background()
	finish := func(c *Campaign) {
		t.Helper()
		if _, err := e.mutate(ctx, c.Project, c.ID, func(x *Campaign) error { x.State, x.Lease = domain.StateCompleted, nil; return nil }); err != nil {
			t.Fatal(err)
		}
		e.releaseSlot(ctx, c.Project, c.ID)
	}
	got, err := e.claim(ctx, nil)
	if err != nil || got == nil || got.ID != heavy[0].ID {
		t.Fatalf("first claim %+v err %v, want the oldest campaign", got, err)
	}
	finish(got)
	got, err = e.claim(ctx, nil)
	if err != nil || got == nil || got.ID != light.ID {
		t.Fatalf("second claim %+v err %v, want the light project's campaign (a-heavy was just served)", got, err)
	}
	finish(got)
	if got, _ = e.claim(ctx, nil); got == nil || got.ID != heavy[1].ID {
		t.Fatalf("third claim %+v, want a-heavy's next campaign", got)
	}
}

// RL-NFR-08: overload returns budget status. A submission beyond the project's backlog limit is
// refused with RESOURCE_LIMIT (HTTP 429) carrying the queue status, nothing is stored, and the
// refusal is counted. An idempotent repeat of an admitted submission is still answered.
func TestAdmissionRefusedWhenBacklogFull(t *testing.T) {
	e := bareEngine(t)
	reg := metrics.NewRegistry()
	e.Metrics = metrics.NewCampaign(reg, 0)
	e.MaxQueuedPerProject = 2
	rel := importWarehouse(t, e)
	ctx := context.Background()
	first, created, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model", IdempotencyKey: "k1"}, "dev")
	if err != nil || !created {
		t.Fatalf("first start: %v created %v", err, created)
	}
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	before := campaignCount(t, e)
	_, _, err = e.Start(ctx, testProject, rel.ID, Options{Mode: "model"}, "dev")
	if domain.CodeOf(err) != domain.CodeResourceLimit {
		t.Fatalf("over the backlog limit: %v, want RESOURCE_LIMIT", err)
	}
	var de *domain.Error
	if !asDomainError(err, &de) || de.Fields["queueLimit"] != "2" || de.Fields["queued"] == "" || de.Fields["retryAfterSeconds"] == "" {
		t.Fatalf("problem fields %+v", de)
	}
	if campaignCount(t, e) != before {
		t.Fatal("a refused submission stored a campaign")
	}
	again, created, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model", IdempotencyKey: "k1"}, "dev")
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("idempotent repeat: %v created %v", err, created)
	}
	if got := metricsText(t, reg); !strings.Contains(got, `rolloutlab_admission_rejected_total{project="demo-order",reason="queue_full"} 1`) {
		t.Fatalf("refusal not counted:\n%s", got)
	}
}

// Claimed (leased) QUEUED campaigns and waiting-for-approval campaigns are not backlog.
func TestBacklogCountsOnlyWaitingForWorker(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	now := domain.Now()
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", Lease: &Lease{Worker: "w", Until: now.Add(time.Minute)}})
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateWaitingApproval, Mode: "model"})
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateDraft, Mode: "model"})
	n, err := e.backlog(context.Background(), testProject)
	if err != nil || n != 2 {
		t.Fatalf("backlog %d err %v, want 2 (one QUEUED without lease, one DRAFT)", n, err)
	}
}

// RL-NFR-08: queue depth, running campaigns and the oldest wait per project for the scrape-time gauges.
func TestQueueStats(t *testing.T) {
	e := bareEngine(t)
	addProject(t, e, "other")
	now := domain.Now()
	putCampaignIn(t, e, testProject, &Campaign{Release: "r", State: domain.StateQueued, Mode: "model"}, now.Add(-2*time.Minute))
	putCampaignIn(t, e, testProject, &Campaign{Release: "r", State: domain.StateQueued, Mode: "model"}, now.Add(-time.Minute))
	putCampaignIn(t, e, testProject, &Campaign{Release: "r", State: domain.StatePlanning, Mode: "model", Lease: &Lease{Worker: "w", Until: now.Add(time.Minute)}}, time.Time{})
	putCampaignIn(t, e, "other", &Campaign{Release: "r", State: domain.StateCompleted, Mode: "model"}, time.Time{})
	stats, err := e.QueueStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]metrics.QueueSample{}
	for _, s := range stats {
		by[s.Project] = s
	}
	d := by[testProject]
	if d.Queued != 2 || d.Running != 1 || d.OldestWait < 110*time.Second || d.OldestWait > 10*time.Minute {
		t.Fatalf("demo-order stats %+v", d)
	}
	if o := by["other"]; o.Queued != 0 || o.Running != 0 || o.OldestWait != 0 {
		t.Fatalf("other stats %+v", o)
	}
}

// RL-NFR-10, §13: lease metrics. A fresh claim counts an acquisition with the queue wait; taking over
// a crashed worker's expired lease counts an expiry and a steal; a poison campaign is counted.
func TestLeaseMetrics(t *testing.T) {
	e := bareEngine(t)
	reg := metrics.NewRegistry()
	e.Metrics = metrics.NewCampaign(reg, 0)
	rel := importWarehouse(t, e)
	ctx := context.Background()
	q := putCampaignIn(t, e, testProject, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"}, domain.Now().Add(-30*time.Second))
	if got, err := e.claim(ctx, &q.ID); err != nil || got == nil {
		t.Fatalf("claim: %v %v", got, err)
	}
	dead := putCampaignIn(t, e, testProject, &Campaign{Release: rel.ID, State: domain.StatePlanning, Mode: "model",
		Lease: &Lease{Worker: "dead-worker", Until: domain.Now().Add(-time.Minute)}}, time.Time{})
	if got, err := e.claim(ctx, &dead.ID); err != nil || got == nil {
		t.Fatalf("takeover: %v %v", got, err)
	}
	poison := putCampaignIn(t, e, testProject, &Campaign{Release: rel.ID, State: domain.StatePlanning, Mode: "model", Crashes: MaxAttempts - 1,
		Lease: &Lease{Worker: "dead-worker", Until: domain.Now().Add(-time.Minute)}}, time.Time{})
	if got, err := e.claim(ctx, &poison.ID); err != nil || got != nil {
		t.Fatalf("poison claimed: %v %v", got, err)
	}
	got := metricsText(t, reg)
	for _, want := range []string{
		`rolloutlab_lease_acquired_total{reason="queued"} 1`,
		`rolloutlab_lease_acquired_total{reason="requeue_expired"} 1`,
		"rolloutlab_lease_expired_total 2",
		"rolloutlab_lease_steals_total 1",
		"rolloutlab_campaigns_poisoned_total 1",
		`rolloutlab_queue_wait_seconds_count{project="demo-order"} 1`,
		`rolloutlab_campaigns_finished_total{project="demo-order",state="FAILED"} 1`,
	} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("missing %s", want)
		}
	}
	if t.Failed() {
		t.Log(got)
	}
}

// RL-NFR-01: the share of the wall-clock budget a campaign used, from its first stage after the
// last time it was queued.
func TestWallBudgetUsed(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &Campaign{Budget: budgetWall(100), History: []Transition{
		{To: domain.StateQueued, At: t0},
		{To: domain.StateModeling, At: t0.Add(10 * time.Second)},
		{To: domain.StateRetrying, At: t0.Add(20 * time.Second)},
		{To: domain.StateQueued, At: t0.Add(20 * time.Second)},
		{To: domain.StateModeling, At: t0.Add(30 * time.Second)},
	}}
	if got, ok := wallBudgetUsed(c, t0.Add(80*time.Second)); !ok || got != 0.5 {
		t.Fatalf("ratio %v ok %v, want 0.5", got, ok)
	}
	if _, ok := wallBudgetUsed(&Campaign{Budget: budgetWall(100), History: []Transition{{To: domain.StateQueued, At: t0}}}, t0); ok {
		t.Fatal("a campaign that never started has no ratio")
	}
	if _, ok := wallBudgetUsed(&Campaign{History: []Transition{{To: domain.StateModeling, At: t0}}}, t0); ok {
		t.Fatal("a campaign without a wall budget has no ratio")
	}
}
