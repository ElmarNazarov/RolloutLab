package lab

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// labOwnerPrefix is the number of campaign-ID characters (after "cmp_") every campaign lab ID
// starts with (campaign pipeline: "<cmp10>-<purpose>-<n>", "<cmp10>-k<k>-r<k>-rb").
const labOwnerPrefix = 10

func campaignKey(id string) string {
	id = strings.TrimPrefix(id, "cmp_")
	if len(id) < labOwnerPrefix {
		return ""
	}
	return id[:labOwnerPrefix]
}

func labKey(labID string) string {
	if len(labID) <= labOwnerPrefix || labID[labOwnerPrefix] != '-' {
		return ""
	}
	return labID[:labOwnerPrefix]
}

// campaignDoc is the subset of a stored campaign the reaper needs.
type campaignDoc struct {
	ID    string               `json:"id"`
	State domain.CampaignState `json:"state"`
	Lease *struct {
		Until time.Time `json:"until"`
	} `json:"lease"`
}

// LeaseGrace is how long after its lease lapsed a non-terminal campaign still protects its labs
// from immediate collection. A live worker whose heartbeat is late (store hiccup, GC pause) keeps
// its lab; within the grace only the lab's own lease label can reap it.
const LeaseGrace = 5 * time.Minute

// StoreOwnership snapshots the campaign store and returns which campaign state owns a lab. A
// campaign is active while it is not terminal and a worker holds a live lease on it; a
// non-terminal campaign whose lease lapsed less than LeaseGrace ago is unknown (lease label
// decides); labs of any other known campaign (terminal, cancelled, queued for retry, dead worker)
// are finished. Take the snapshot only after listing the lab objects it will judge (RunReaper):
// a lab that exists at listing time was created after its campaign was claimed, so a later
// snapshot sees that claim's lease.
func StoreOwnership(ctx context.Context, st storage.Store, now time.Time) (func(labID string) Ownership, error) {
	projects, err := st.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	owners := map[string]Ownership{}
	for _, p := range projects {
		cursor := ""
		for {
			recs, next, err := st.List(ctx, storage.KindCampaign, p.ID, storage.ListQuery{Limit: 500, Cursor: cursor})
			if err != nil {
				return nil, err
			}
			for _, r := range recs {
				var c campaignDoc
				if err := json.Unmarshal(r.Doc, &c); err != nil {
					continue
				}
				if c.ID == "" {
					c.ID = r.ID
				}
				k := campaignKey(c.ID)
				if k == "" {
					continue
				}
				o := OwnerFinished
				switch {
				case c.State.Terminal() || c.Lease == nil:
				case c.Lease.Until.After(now):
					o = OwnerActive
				case now.Sub(c.Lease.Until) < LeaseGrace:
					o = OwnerUnknown
				}
				if prev, seen := owners[k]; !seen || rank(o) > rank(prev) {
					owners[k] = o
				}
			}
			if next == "" || len(recs) == 0 {
				break
			}
			cursor = next
		}
	}
	return func(labID string) Ownership {
		k := labKey(labID)
		if k == "" {
			return OwnerUnknown
		}
		o, ok := owners[k]
		if !ok {
			return OwnerUnknown
		}
		return o
	}, nil
}

// rank orders ownership by how strongly it protects a lab when several campaigns share a key.
func rank(o Ownership) int {
	switch o {
	case OwnerActive:
		return 3
	case OwnerUnknown:
		return 2
	case OwnerFinished:
		return 1
	}
	return 0
}

// Reaper collects lab objects according to an ownership oracle. Implementations list every lab
// object before they consult owner for the first time.
type Reaper interface {
	ReapOwned(ctx context.Context, now time.Time, owner func(labID string) Ownership) ([]string, error)
}

// RunReaper reaps orphaned labs at start-up and then every interval until ctx ends. Every process
// that runs an engine worker (serve --worker, worker, mcp) runs it, so labs of killed workers and
// finished or cancelled campaigns never outlive them (RL-NFR-10, RL-FR-34, §17.3 cleanup drills).
// When the store cannot be read, only labs with an expired lease are collected.
func RunReaper(ctx context.Context, r Reaper, st storage.Store, interval time.Duration, log *slog.Logger) {
	if interval <= 0 {
		interval = time.Minute
	}
	for ctx.Err() == nil {
		now := domain.Now()
		var owner func(string) Ownership
		if st != nil {
			owner = lazyOwnership(ctx, st, log)
		}
		if n, err := r.ReapOwned(ctx, now, owner); err != nil {
			log.Warn("reaper failed", "err", err)
		} else if len(n) > 0 {
			log.Info("reaped orphaned labs", "labs", n)
		}
		select {
		case <-ctx.Done():
		case <-time.After(interval):
		}
	}
}

// lazyOwnership defers the campaign-store snapshot to the first ownership question, which a Reaper
// asks only after it listed the lab objects (see StoreOwnership). The snapshot is taken once per
// pass. When the store cannot be read every lab is unknown: only expired lab leases are reaped.
func lazyOwnership(ctx context.Context, st storage.Store, log *slog.Logger) func(string) Ownership {
	var (
		once  sync.Once
		owner func(string) Ownership
	)
	return func(labID string) Ownership {
		once.Do(func() {
			o, err := StoreOwnership(ctx, st, domain.Now())
			if err != nil {
				log.Warn("reaper: campaign store unavailable; reaping expired leases only", "err", err)
				o = func(string) Ownership { return OwnerUnknown }
			}
			owner = o
		})
		return owner(labID)
	}
}
