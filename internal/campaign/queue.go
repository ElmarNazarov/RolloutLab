package campaign

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/metrics"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// AdmissionRetryAfter is the Retry-After hint returned with a refused (backlog full) submission.
const AdmissionRetryAfter = 30 * time.Second

// projectQueue is one project's view of the claimable campaigns at one instant (RL-NFR-08).
type projectQueue struct {
	project string
	byState map[domain.CampaignState][]storage.Record
	live    map[string]bool // campaigns holding a live lease (running, also claimed-but-still-QUEUED)
	queued  int             // QUEUED campaigns without a live lease
	drafts  int             // DRAFT or VALIDATING campaigns (admitted, not yet queued)
	oldest  time.Time       // queue entry time of the oldest queued campaign (zero: none)
	served  time.Time       // when a worker last leased a campaign of this project (zero: never)
}

// queuedAt is when the campaign last entered QUEUED (its creation time for records without history).
func queuedAt(c *Campaign) time.Time {
	for i := len(c.History) - 1; i >= 0; i-- {
		if c.History[i].To == domain.StateQueued {
			return c.History[i].At
		}
	}
	return c.CreatedAt
}

// viewProject lists the project's claimable campaigns (and, with drafts, its DRAFT/VALIDATING ones).
// QUEUED records are ordered FIFO by queue entry time.
func (e *Engine) viewProject(ctx context.Context, project string, now time.Time, drafts bool) (*projectQueue, error) {
	q := &projectQueue{project: project, byState: map[domain.CampaignState][]storage.Record{}, live: map[string]bool{}}
	queuedTimes := map[string]time.Time{}
	for _, st := range claimStates {
		recs, _, err := e.Store.List(ctx, storage.KindCampaign, project, storage.ListQuery{Status: string(st), Limit: 200})
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			var c Campaign
			if r.Decode(&c) != nil {
				continue
			}
			if c.Lease != nil && c.Lease.Until.After(now) {
				q.live[c.ID] = true
				continue
			}
			if st == domain.StateQueued {
				at := queuedAt(&c)
				queuedTimes[r.ID] = at
				q.queued++
				if q.oldest.IsZero() || at.Before(q.oldest) {
					q.oldest = at
				}
			}
		}
		if st == domain.StateQueued {
			sort.SliceStable(recs, func(i, j int) bool {
				ti, tj := queuedTimes[recs[i].ID], queuedTimes[recs[j].ID]
				if !ti.Equal(tj) {
					return ti.Before(tj)
				}
				return recs[i].ID < recs[j].ID
			})
		}
		q.byState[st] = recs
	}
	if rec, err := e.Store.Get(ctx, storage.KindQuota, project, slotsID(project)); err == nil {
		var s projectSlots
		if rec.Decode(&s) == nil {
			q.served = s.LastClaim
		}
	} else if !storage.IsNotFound(err) {
		return nil, err
	}
	if drafts {
		for _, st := range []domain.CampaignState{domain.StateDraft, domain.StateValidating} {
			recs, _, err := e.Store.List(ctx, storage.KindCampaign, project, storage.ListQuery{Status: string(st), Limit: 200})
			if err != nil {
				return nil, err
			}
			q.drafts += len(recs)
		}
	}
	return q, nil
}

// fairOrder sorts projects for claiming (RL-NFR-08): fewest running campaigns first (fair share of
// workers), then the least recently served project (round robin, also with a single worker), then
// the project whose oldest queued campaign has waited longest, then by id.
func fairOrder(qs []*projectQueue) {
	sort.SliceStable(qs, func(i, j int) bool {
		a, b := qs[i], qs[j]
		if len(a.live) != len(b.live) {
			return len(a.live) < len(b.live)
		}
		if !a.served.Equal(b.served) {
			return a.served.Before(b.served)
		}
		if a.oldest.IsZero() != b.oldest.IsZero() {
			return !a.oldest.IsZero()
		}
		if !a.oldest.Equal(b.oldest) {
			return a.oldest.Before(b.oldest)
		}
		return a.project < b.project
	})
}

// QueueStats reports queue depth, running campaigns and the oldest wait per project for the
// scrape-time gauges (RL-NFR-08, §13 backlog and starvation alerts).
func (e *Engine) QueueStats(ctx context.Context) ([]metrics.QueueSample, error) {
	projects, err := e.Store.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	now := domain.Now()
	out := make([]metrics.QueueSample, 0, len(projects))
	for _, p := range projects {
		q, err := e.viewProject(ctx, p.ID, now, false)
		if err != nil {
			return nil, err
		}
		s := metrics.QueueSample{Project: p.ID, Queued: q.queued, Running: len(q.live)}
		if !q.oldest.IsZero() {
			s.OldestWait = max(now.Sub(q.oldest), 0)
		}
		out = append(out, s)
	}
	return out, nil
}

// QueueLimit is the effective per-project backlog limit (RL-NFR-08).
func (e *Engine) QueueLimit() int {
	switch n := e.MaxQueuedPerProject; {
	case n <= 0:
		return policy.DefaultQueuedCampaigns
	case n > policy.HardMaxQueuedCampaigns:
		return policy.HardMaxQueuedCampaigns
	default:
		return n
	}
}

// GlobalQueueLimit is the effective backlog limit across all projects (RL-NFR-08 load shedding).
func (e *Engine) GlobalQueueLimit() int {
	switch n := e.MaxQueuedGlobal; {
	case n <= 0:
		return policy.DefaultQueuedCampaignsGlobal
	case n > policy.HardMaxQueuedCampaignsGlobal:
		return policy.HardMaxQueuedCampaignsGlobal
	default:
		return n
	}
}

// globalBacklog counts the campaigns waiting for a worker in every project (see backlog).
func (e *Engine) globalBacklog(ctx context.Context, now time.Time) (int, error) {
	projects, err := e.Store.ListAllProjects(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range projects {
		q, err := e.viewProject(ctx, p.ID, now, true)
		if err != nil {
			return 0, err
		}
		n += q.queued + q.drafts
	}
	return n, nil
}

// backlog counts the project's admitted campaigns that wait for a worker: QUEUED without a live lease,
// plus DRAFT/VALIDATING ones still on their way to QUEUED. Campaigns waiting for an approval or an
// input are not backlog: they occupy no worker.
func (e *Engine) backlog(ctx context.Context, project string) (int, error) {
	q, err := e.viewProject(ctx, project, domain.Now(), true)
	if err != nil {
		return 0, err
	}
	return q.queued + q.drafts, nil
}

// lockAdmission serialises the backlog check and the insert of one project's submissions in this
// process, so concurrent submissions cannot all pass the check. Across several API replicas the
// limit can be exceeded by at most the number of concurrent in-flight submissions minus one.
func (e *Engine) lockAdmission(project string) func() {
	e.mu.Lock()
	if e.admit == nil {
		e.admit = map[string]*sync.Mutex{}
	}
	m, ok := e.admit[project]
	if !ok {
		m = &sync.Mutex{}
		e.admit[project] = m
	}
	e.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// admitCheck refuses a new submission when the project's backlog is at its limit. Overload returns
// budget status (RL-NFR-08): RESOURCE_LIMIT (HTTP 429) with the backlog, limit, running campaigns
// and a retry hint, and nothing is stored. When the project has room but the backlog of all projects
// together is at the global limit, the submission is shed: RESOURCE_LIMIT scoped to the server
// (fields scope=server, queuedGlobal, globalQueueLimit; HTTP 503), counted in
// rolloutlab_requests_shed_total. The global check is serialised per project only, so concurrent
// submissions to different projects (or through several API replicas) can pass it together.
func (e *Engine) admitCheck(ctx context.Context, project string) error {
	now := domain.Now()
	q, err := e.viewProject(ctx, project, now, true)
	if err != nil {
		return err
	}
	limit, n := e.QueueLimit(), q.queued+q.drafts
	if n < limit {
		total, err := e.globalBacklog(ctx, now)
		if err != nil {
			return err
		}
		glimit := e.GlobalQueueLimit()
		if total < glimit {
			return nil
		}
		e.Metrics.AdmissionRejected(project, metrics.ShedGlobalQueue)
		e.Metrics.RequestShed(metrics.ShedGlobalQueue)
		return &domain.Error{Code: domain.CodeResourceLimit,
			Message: fmt.Sprintf("the server has %d campaigns waiting for a worker across all projects; its global backlog limit is %d. Retry later", total, glimit),
			Fields: map[string]string{
				"scope":             "server",
				"queuedGlobal":      strconv.Itoa(total),
				"globalQueueLimit":  strconv.Itoa(glimit),
				"retryAfterSeconds": strconv.Itoa(int(AdmissionRetryAfter.Seconds())),
			}}
	}
	e.Metrics.AdmissionRejected(project, "queue_full")
	return &domain.Error{Code: domain.CodeResourceLimit,
		Message: fmt.Sprintf("project %s has %d campaigns waiting for a worker; its backlog limit is %d. Retry after running campaigns finish", project, n, limit),
		Fields: map[string]string{
			"queued":            strconv.Itoa(n),
			"queueLimit":        strconv.Itoa(limit),
			"running":           strconv.Itoa(len(q.live)),
			"retryAfterSeconds": strconv.Itoa(int(AdmissionRetryAfter.Seconds())),
		}}
}

// wallBudgetUsed is the share of the wall-clock budget a campaign used: from its first stage after it
// last entered QUEUED until now. ok is false when it never started or has no wall budget.
func wallBudgetUsed(c *Campaign, now time.Time) (float64, bool) {
	if c.Budget.MaxWallSeconds <= 0 {
		return 0, false
	}
	var start time.Time
	for i := len(c.History) - 1; i >= 0; i-- {
		h := c.History[i]
		if h.To == domain.StateQueued {
			break
		}
		if h.To == domain.StateModeling {
			start = h.At
		}
	}
	if start.IsZero() {
		return 0, false
	}
	return now.Sub(start).Seconds() / float64(c.Budget.MaxWallSeconds), true
}
