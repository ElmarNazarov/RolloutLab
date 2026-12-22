package campaign

import (
	"context"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// projectSlots is the per-project record of claimed campaigns (RL-NFR-01). Every claim reserves a slot in
// it with compare-and-swap before the campaign lease is written, so two workers that counted the project
// at the same time cannot both start a campaign beyond maxConcurrentCampaigns: the second reservation
// conflicts, re-reads and sees the first. Holders expire with their lease (a dead worker frees its slot);
// the heartbeat extends them and a finish releases them.
type projectSlots struct {
	Holders map[string]slotHolder `json:"holders"`
	// LastClaim is when a worker last leased a campaign of this project: the fair claim order serves
	// the least recently served project first among equals (RL-NFR-08).
	LastClaim time.Time `json:"lastClaim,omitzero"`
}

type slotHolder struct {
	Worker  string    `json:"worker"`
	Attempt int       `json:"attempt"`
	Token   string    `json:"token,omitempty"`
	Until   time.Time `json:"until"`
}

func slotsID(project string) string { return "campaign-slots:" + project }

// updateSlots applies fn to the project's slot record under optimistic concurrency, creating it when
// missing. fn returns false to leave the record unchanged.
func (e *Engine) updateSlots(ctx context.Context, project string, fn func(s *projectSlots) bool) (bool, error) {
	for i := 0; i < 20; i++ {
		rec, err := e.Store.Get(ctx, storage.KindQuota, project, slotsID(project))
		exists := err == nil
		if err != nil && !storage.IsNotFound(err) {
			return false, err
		}
		s := projectSlots{}
		if exists {
			if err := rec.Decode(&s); err != nil {
				return false, err
			}
		}
		if s.Holders == nil {
			s.Holders = map[string]slotHolder{}
		}
		if !fn(&s) {
			return false, nil
		}
		nr, err := storage.NewRecord(storage.KindQuota, project, slotsID(project), s)
		if err != nil {
			return false, err
		}
		if exists {
			nr.CreatedAt = rec.CreatedAt
			_, err = e.Store.Update(ctx, nr, rec.Version)
		} else {
			err = e.Store.Put(ctx, nr)
		}
		if err != nil {
			if storage.IsConflict(err) {
				time.Sleep(time.Duration(i+1) * 5 * time.Millisecond)
				continue
			}
			return false, err
		}
		return true, nil
	}
	return false, storage.ErrConflict
}

// reserveSlot adds campaign c to its project's running set unless the project is at its cap. live holds
// the campaigns whose records carry a live lease (counted even when their slot expired). It refuses when
// another worker or attempt holds a live slot for c itself: two workers racing for the same campaign never
// take over each other's holder (RL-NFR-01). It returns the reservation's token, which identifies this
// holder for releaseOwnSlot, and whether the slot was reserved.
func (e *Engine) reserveSlot(ctx context.Context, c *Campaign, live map[string]bool, until time.Time) (string, bool, error) {
	token := domain.NewID("slot")
	ok, err := e.updateSlots(ctx, c.Project, func(s *projectSlots) bool {
		now := domain.Now()
		running := map[string]bool{}
		for id, h := range s.Holders {
			if !h.Until.After(now) {
				delete(s.Holders, id)
				continue
			}
			running[id] = true
		}
		if _, held := s.Holders[c.ID]; held {
			return false // a live holder for this campaign (another worker, another attempt or another claim)
		}
		for id := range live {
			running[id] = true
		}
		delete(running, c.ID)
		if c.ConcurrencyLimit > 0 && len(running) >= c.ConcurrencyLimit {
			return false
		}
		s.Holders[c.ID] = slotHolder{Worker: e.Worker, Attempt: c.Attempt, Token: token, Until: until}
		s.LastClaim = now
		return true
	})
	if err != nil || !ok {
		return "", false, err
	}
	return token, true, nil
}

// extendSlot keeps the running campaign's slot alive (heartbeat). It is re-added if it was pruned, but a
// live holder of another worker or attempt is never overwritten.
func (e *Engine) extendSlot(ctx context.Context, c *Campaign, until time.Time) {
	_, _ = e.updateSlots(ctx, c.Project, func(s *projectSlots) bool {
		h, ok := s.Holders[c.ID]
		if ok && h.Until.After(domain.Now()) && (h.Worker != e.Worker || h.Attempt != c.Attempt) {
			return false
		}
		if !ok || h.Worker != e.Worker || h.Attempt != c.Attempt {
			h = slotHolder{Worker: e.Worker, Attempt: c.Attempt}
		}
		h.Until = until
		s.Holders[c.ID] = h
		return true
	})
}

// releaseSlot frees a terminal campaign's slot, whoever holds it: a finished campaign runs nowhere.
func (e *Engine) releaseSlot(ctx context.Context, project, id string) {
	_, _ = e.updateSlots(ctx, project, func(s *projectSlots) bool {
		if _, ok := s.Holders[id]; !ok {
			return false
		}
		delete(s.Holders, id)
		return true
	})
}

// releaseOwnSlot frees the campaign's slot only while it is still held by own (same worker and attempt,
// and the same reservation token when own.Token is set): a failed claim or a shutdown release never
// removes the holder of the worker that now runs the campaign (RL-NFR-01).
func (e *Engine) releaseOwnSlot(ctx context.Context, project, id string, own slotHolder) {
	_, _ = e.updateSlots(ctx, project, func(s *projectSlots) bool {
		h, ok := s.Holders[id]
		if !ok || h.Worker != own.Worker || h.Attempt != own.Attempt || (own.Token != "" && h.Token != own.Token) {
			return false
		}
		delete(s.Holders, id)
		return true
	})
}
