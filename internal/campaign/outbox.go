package campaign

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// Outbox record states (RL-NFR-09). A notification is written in the same atomic commit as the
// terminal campaign state (see effects.outbox) and delivered at least once by DispatchOutbox.
const (
	OutboxPending    = "pending"
	OutboxDelivering = "delivering"
	OutboxDelivered  = "delivered"
	OutboxDead       = "dead"
)

// MaxOutboxAttempts caps delivery attempts of one notification; it is then marked dead and audited.
const MaxOutboxAttempts = 8

// OutboxMessage is the notification of a terminal campaign. It carries no secrets and no evidence;
// consumers fetch details through the authenticated API.
type OutboxMessage struct {
	Campaign string               `json:"campaign"`
	Project  string               `json:"project"`
	Release  string               `json:"release"`
	State    domain.CampaignState `json:"state"`
	Verdict  domain.Verdict       `json:"verdict"`
	Attempt  int                  `json:"attempt"`
	Gate     *policy.GateDecision `json:"gate,omitempty"`
}

// OutboxSink delivers notifications to one consumer. Deliver must be idempotent for a delivery id:
// the dispatcher delivers at least once, and the id (the outbox record id) is the de-duplication key
// a consumer uses to drop repeats.
type OutboxSink interface {
	Name() string
	Deliver(ctx context.Context, deliveryID string, msg OutboxMessage) error
}

type outboxDoc struct {
	Message   OutboxMessage   `json:"message"`
	Attempts  int             `json:"attempts"`
	Delivered map[string]bool `json:"delivered,omitempty"` // sink name -> acknowledged
	NextAt    time.Time       `json:"nextAt,omitempty"`
	ClaimedBy string          `json:"claimedBy,omitempty"`
	ClaimEnd  time.Time       `json:"claimEnd,omitempty"`
	LastError string          `json:"lastError,omitempty"`
}

// outboxBackoff is the delay before attempt n+1 (exponential, capped at 10 minutes).
func outboxBackoff(attempts int) time.Duration {
	d := time.Second << min(attempts, 10)
	if d > 10*time.Minute {
		d = 10 * time.Minute
	}
	return d
}

// DispatchOutbox delivers due notifications of every project to the engine's sinks and reports how
// many records it settled (delivered or dead). Each record is claimed with compare-and-swap, so
// concurrent dispatchers never deliver the same record at the same time; a claim of a crashed
// dispatcher expires after the lease TTL. Per-sink acknowledgements are kept on the record, so a
// retry never re-delivers to a sink that already acknowledged it.
func (e *Engine) DispatchOutbox(ctx context.Context) (int, error) {
	projects, err := e.Store.ListAllProjects(ctx)
	if err != nil {
		return 0, err
	}
	ids := make([]string, 0, len(projects))
	for _, p := range projects {
		ids = append(ids, p.ID)
	}
	sort.Strings(ids)
	settled := 0
	for _, p := range ids {
		for _, st := range []string{OutboxPending, OutboxDelivering} {
			recs, _, err := e.Store.List(ctx, storage.KindOutbox, p, storage.ListQuery{Status: st, Limit: 100})
			if err != nil {
				return settled, err
			}
			for _, r := range recs {
				if ctx.Err() != nil {
					return settled, ctx.Err()
				}
				done, err := e.dispatchOne(ctx, r)
				if err != nil {
					continue // lost the claim or the store failed: the next pass retries
				}
				if done {
					settled++
				}
			}
		}
	}
	return settled, nil
}

func (e *Engine) dispatchOne(ctx context.Context, r storage.Record) (bool, error) {
	var d outboxDoc
	if err := r.Decode(&d); err != nil {
		return false, err
	}
	now := domain.Now()
	if r.Status == OutboxDelivering && d.ClaimEnd.After(now) {
		return false, nil // another dispatcher holds it
	}
	if r.Status == OutboxPending && d.NextAt.After(now) {
		return false, nil // backing off
	}
	// Claim.
	d.ClaimedBy, d.ClaimEnd = e.Worker, now.Add(e.leaseTTL())
	claimed, err := e.saveOutbox(ctx, r, OutboxDelivering, d)
	if err != nil {
		return false, err
	}
	if d.Delivered == nil {
		d.Delivered = map[string]bool{}
	}
	var lastErr error
	for _, s := range e.Sinks {
		if d.Delivered[s.Name()] {
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.Deliver(dctx, r.ID, d.Message)
		cancel()
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", s.Name(), err)
			continue
		}
		d.Delivered[s.Name()] = true
	}
	d.ClaimedBy, d.ClaimEnd = "", time.Time{}
	status := OutboxDelivered
	if lastErr != nil {
		d.Attempts++
		d.LastError = lastErr.Error()
		d.NextAt = domain.Now().Add(outboxBackoff(d.Attempts))
		status = OutboxPending
		if d.Attempts >= MaxOutboxAttempts {
			status = OutboxDead
		}
	} else {
		d.LastError = ""
	}
	if _, err := e.saveOutbox(ctx, claimed, status, d); err != nil {
		return false, err
	}
	if status == OutboxDead {
		_ = e.audit(ctx, r.Project, "system:outbox", "outbox.dead",
			fmt.Sprintf("%s (campaign %s) after %d attempts: %s", r.ID, d.Message.Campaign, d.Attempts, d.LastError))
	}
	return status != OutboxPending, nil
}

func (e *Engine) saveOutbox(ctx context.Context, r storage.Record, status string, d outboxDoc) (storage.Record, error) {
	nr, err := storage.NewRecord(storage.KindOutbox, r.Project, r.ID, d)
	if err != nil {
		return storage.Record{}, err
	}
	nr.Status, nr.Key, nr.CreatedAt = status, r.Key, r.CreatedAt
	return e.Store.Update(ctx, nr, r.Version)
}
