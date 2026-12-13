package campaign

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
)

// countingRuntime records how many labs are open at once.
type countingRuntime struct {
	lab.Runtime
	open, peak atomic.Int32
	failUp     bool
}

func (c *countingRuntime) Name() string { return "counting" }

func (c *countingRuntime) Up(_ context.Context, m lab.Manifest) (*lab.Lab, error) {
	if c.failUp {
		return nil, errors.New("engine down")
	}
	n := c.open.Add(1)
	for {
		p := c.peak.Load()
		if n <= p || c.peak.CompareAndSwap(p, n) {
			break
		}
	}
	return &lab.Lab{ID: m.LabID}, nil
}

func (c *countingRuntime) Down(context.Context, *lab.Lab) error {
	c.open.Add(-1)
	return nil
}

// RL-NFR-01: maxParallelLabs caps the open labs of a project across campaigns; extra labs wait for a
// free slot, a failed Up frees its slot, and a waiting Up gives up when its context ends.
func TestProjectLabCapAcrossCampaigns(t *testing.T) {
	restore := labSlotWait
	labSlotWait = 5 * time.Millisecond
	defer func() { labSlotWait = restore }()
	e := bareEngine(t)
	rt := &countingRuntime{}
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		c := &Campaign{ID: "cmp_" + string(rune('a'+i)), Project: testProject}
		p := e.projectLabs(rt, c, 2)
		for j := 0; j < 3; j++ {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				l, err := p.Up(context.Background(), lab.Manifest{LabID: c.ID + "-" + string(rune('0'+j)), LeaseSeconds: 60})
				if err != nil {
					t.Error(err)
					return
				}
				time.Sleep(10 * time.Millisecond)
				_ = p.Down(context.Background(), l)
			}(j)
		}
	}
	wg.Wait()
	if rt.peak.Load() > 2 || rt.peak.Load() == 0 {
		t.Fatalf("peak open labs %d, cap 2", rt.peak.Load())
	}

	// A failed Up frees its slot.
	bad := e.projectLabs(&countingRuntime{failUp: true}, &Campaign{ID: "cmp_bad", Project: testProject}, 1)
	if _, err := bad.Up(context.Background(), lab.Manifest{LabID: "bad-1"}); err == nil {
		t.Fatal("Up error swallowed")
	}
	ok := e.projectLabs(rt, &Campaign{ID: "cmp_ok", Project: testProject}, 1)
	held, err := ok.Up(context.Background(), lab.Manifest{LabID: "ok-1"})
	if err != nil {
		t.Fatalf("slot of a failed Up was not freed: %v", err)
	}
	// The project is now full: a waiting Up gives up with RESOURCE_LIMIT when its context ends.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := ok.Up(ctx, lab.Manifest{LabID: "ok-2"}); domain.CodeOf(err) != domain.CodeResourceLimit {
		t.Fatalf("full project: %v", err)
	}
	_ = ok.Down(context.Background(), held)
	if l, err := ok.Up(context.Background(), lab.Manifest{LabID: "ok-3"}); err != nil {
		t.Fatalf("slot not freed by Down: %v", err)
	} else {
		_ = ok.Down(context.Background(), l)
	}
}

type notingRuntime struct{ lab.Runtime }

func (notingRuntime) Up(_ context.Context, m lab.Manifest) (*lab.Lab, error) {
	return &lab.Lab{ID: m.LabID, Notes: []string{lab.UnknownNotePrefix + "image of api-new ships content under VOLUME /srv; the lab mounts an empty size-capped tmpfs there"}}, nil
}

// RL-FR-11: notes a lab reports while running (image content hidden by a VOLUME tmpfs) become
// UNKNOWN coverage gaps of the campaign, once each.
func TestLabNotesBecomeCoverageGaps(t *testing.T) {
	r := &run{}
	rt := &notedLabs{Runtime: notingRuntime{}, notes: &r.labNotes}
	for i := 0; i < 2; i++ {
		if _, err := rt.Up(context.Background(), lab.Manifest{LabID: "l"}); err != nil {
			t.Fatal(err)
		}
	}
	gaps := r.unmodeled()
	if len(gaps) != 1 || gaps[0].Kind != "unmodeledLabComponent" || gaps[0].Detail == "" {
		t.Fatalf("gaps: %+v", gaps)
	}
}
