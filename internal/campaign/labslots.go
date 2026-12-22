package campaign

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/metrics"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// labSlots is the per-project record of open labs (RL-NFR-01). maxParallelLabs caps the labs of a
// whole project, not only of one campaign: every Up first reserves a slot with compare-and-swap and
// Down frees it. Holders carry the lab's lease, so a dead worker's slot expires with its lab.
type labSlots struct {
	Holders map[string]labSlotHolder `json:"holders"` // lab id -> holder
}

type labSlotHolder struct {
	Campaign string    `json:"campaign"`
	Worker   string    `json:"worker"`
	Until    time.Time `json:"until"`
}

func labSlotsID(project string) string { return "lab-slots:" + project }

// labSlotWait is how often a waiting Up re-checks the project's lab slots.
var labSlotWait = 500 * time.Millisecond

func (e *Engine) updateLabSlots(ctx context.Context, project string, fn func(s *labSlots) bool) (bool, error) {
	for i := 0; i < 20; i++ {
		rec, err := e.Store.Get(ctx, storage.KindQuota, project, labSlotsID(project))
		exists := err == nil
		if err != nil && !storage.IsNotFound(err) {
			return false, err
		}
		s := labSlots{}
		if exists {
			if err := rec.Decode(&s); err != nil {
				return false, err
			}
		}
		if s.Holders == nil {
			s.Holders = map[string]labSlotHolder{}
		}
		if !fn(&s) {
			return false, nil
		}
		nr, err := storage.NewRecord(storage.KindQuota, project, labSlotsID(project), s)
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

// projectLabs is the lab runtime a campaign uses: it enforces the project-wide lab cap around Up and
// Down and delegates everything else.
type projectLabs struct {
	lab.Runtime
	e        *Engine
	project  string
	campaign string
	limit    int
}

// Unwrap returns the wrapped runtime (lab.StallsThroughProxy).
func (p *projectLabs) Unwrap() lab.Runtime { return p.Runtime }

func (e *Engine) projectLabs(rt lab.Runtime, c *Campaign, limit int) lab.Runtime {
	if limit <= 0 {
		return rt
	}
	return &projectLabs{Runtime: rt, e: e, project: c.Project, campaign: c.ID, limit: limit}
}

// Up waits until the project has a free lab slot (or ctx ends), then brings the lab up.
func (p *projectLabs) Up(ctx context.Context, m lab.Manifest) (*lab.Lab, error) {
	lease := m.LeaseSeconds
	if lease <= 0 {
		lease = 3600
	}
	for {
		until := domain.Now().Add(time.Duration(lease) * time.Second)
		ok, err := p.e.updateLabSlots(ctx, p.project, func(s *labSlots) bool {
			now := domain.Now()
			for id, h := range s.Holders {
				if !h.Until.After(now) {
					delete(s.Holders, id)
				}
			}
			if len(s.Holders) >= p.limit {
				return false
			}
			s.Holders[m.LabID] = labSlotHolder{Campaign: p.campaign, Worker: p.e.Worker, Until: until}
			return true
		})
		if err != nil {
			return nil, err
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			p.e.Metrics.BudgetExhausted(p.project, metrics.ResourceParallelLabs)
			return nil, domain.Wrap(domain.CodeResourceLimit, ctx.Err(), "project %s is at its maxParallelLabs (%d); no lab slot became free", p.project, p.limit)
		case <-time.After(labSlotWait):
		}
	}
	l, err := p.Runtime.Up(ctx, m)
	if err != nil {
		p.release(m.LabID)
		return nil, err
	}
	return l, nil
}

// Down tears the lab down and frees its slot.
func (p *projectLabs) Down(ctx context.Context, l *lab.Lab) error {
	err := p.Runtime.Down(ctx, l)
	p.release(l.ID)
	return err
}

func (p *projectLabs) release(labID string) {
	_, _ = p.e.updateLabSlots(context.Background(), p.project, func(s *labSlots) bool {
		if _, ok := s.Holders[labID]; !ok {
			return false
		}
		delete(s.Holders, labID)
		return true
	})
}

// labNotes is a concurrency-safe, de-duplicated list of lab notes.
type labNotes struct {
	mu    sync.Mutex
	items []string
}

func (n *labNotes) add(notes []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, x := range notes {
		if !slices.Contains(n.items, x) {
			n.items = append(n.items, x)
		}
	}
}

func (n *labNotes) list() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.items...)
}

// notedLabs copies the notes a lab reports while it runs (for example image content hidden under a
// VOLUME tmpfs) into the campaign, where UNKNOWN notes become coverage gaps (RL-FR-11).
type notedLabs struct {
	lab.Runtime
	notes *labNotes
}

// Unwrap returns the wrapped runtime (lab.StallsThroughProxy).
func (n *notedLabs) Unwrap() lab.Runtime { return n.Runtime }

func (n *notedLabs) Up(ctx context.Context, m lab.Manifest) (*lab.Lab, error) {
	l, err := n.Runtime.Up(ctx, m)
	if l != nil {
		n.notes.add(lab.NotesOf(l))
	}
	return l, err
}

func (n *notedLabs) StartReplica(ctx context.Context, l *lab.Lab, decl string, index int) (*lab.Instance, error) {
	in, err := n.Runtime.StartReplica(ctx, l, decl, index)
	n.notes.add(lab.NotesOf(l))
	return in, err
}
