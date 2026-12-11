package campaign

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

type recordingSink struct {
	name  string
	mu    sync.Mutex
	fail  int // fail this many deliveries first
	calls []string
	msgs  []OutboxMessage
}

func (s *recordingSink) Name() string { return s.name }

func (s *recordingSink) Deliver(_ context.Context, id string, m OutboxMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, id)
	if s.fail > 0 {
		s.fail--
		return errors.New("consumer unavailable")
	}
	s.msgs = append(s.msgs, m)
	return nil
}

func outboxRecs(t *testing.T, e *Engine, status string) []storage.Record {
	t.Helper()
	recs, _, err := e.Store.List(context.Background(), storage.KindOutbox, testProject, storage.ListQuery{Status: status})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// RL-NFR-09: the terminal state, its finished event and its outbox row are written in one commit.
func TestFinishCommitsEventAndOutboxAtomically(t *testing.T) {
	e := bareEngine(t)
	c := putCampaign(t, e, &Campaign{State: domain.StateVerifying, Mode: "model"})
	out, err := e.finish(context.Background(), c, domain.StateCompleted, domain.VerdictModelOnly, nil)
	if err != nil || out.State != domain.StateCompleted {
		t.Fatalf("finish: %+v %v", out, err)
	}
	pend := outboxRecs(t, e, OutboxPending)
	if len(pend) != 1 || pend[0].Key != c.ID+":COMPLETED:1" {
		t.Fatalf("outbox rows: %+v", pend)
	}
	evs, _ := e.Store.Events(context.Background(), testProject, c.ID, 0, 0)
	if len(evs) == 0 || evs[len(evs)-1].Type != "finished" {
		t.Fatalf("finished event missing: %+v", evs)
	}
	// Finishing again is a no-op: no second notification.
	if _, err := e.finish(context.Background(), out, domain.StateCompleted, domain.VerdictModelOnly, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(outboxRecs(t, e, OutboxPending)); n != 1 {
		t.Fatalf("second finish wrote %d outbox rows", n)
	}
}

// failingCommitStore fails every Commit, as a crashed database would mid-write.
type failingCommitStore struct{ storage.Store }

func (failingCommitStore) Commit(context.Context, storage.Batch) (storage.Record, error) {
	return storage.Record{}, errors.New("store: connection reset")
}

// RL-NFR-09: when the commit fails, neither the state, nor the event, nor the outbox row exists.
func TestFinishCommitFailureLeavesNothing(t *testing.T) {
	e := bareEngine(t)
	c := putCampaign(t, e, &Campaign{State: domain.StateVerifying, Mode: "model"})
	inner := e.Store
	e.Store = failingCommitStore{inner}
	if _, err := e.finish(context.Background(), c, domain.StateCompleted, domain.VerdictModelOnly, nil); err == nil {
		t.Fatal("finish succeeded although the commit failed")
	}
	e.Store = inner
	if got := get(t, e, c.ID); got.State != domain.StateVerifying {
		t.Fatalf("state changed without its effects: %s", got.State)
	}
	if n := len(outboxRecs(t, e, OutboxPending)); n != 0 {
		t.Fatalf("outbox row without state change: %d", n)
	}
	if evs, _ := e.Store.Events(context.Background(), testProject, c.ID, 0, 0); len(evs) != 0 {
		t.Fatalf("event without state change: %+v", evs)
	}
}

// RL-NFR-09: the dispatcher delivers at least once with the outbox id as de-duplication key, retries
// with backoff, never re-delivers to a sink that acknowledged, and marks a record dead after
// MaxOutboxAttempts.
func TestDispatchOutboxRetriesAndDeduplicates(t *testing.T) {
	e := bareEngine(t)
	ok := &recordingSink{name: "audit"}
	flaky := &recordingSink{name: "ci", fail: 1}
	e.Sinks = []OutboxSink{ok, flaky}
	c := putCampaign(t, e, &Campaign{State: domain.StateVerifying, Mode: "model"})
	if _, err := e.finish(context.Background(), c, domain.StateCompleted, domain.VerdictModelOnly, nil); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if n, err := e.DispatchOutbox(ctx); err != nil || n != 0 {
		t.Fatalf("first pass: settled %d %v", n, err)
	}
	if len(ok.calls) != 1 || len(flaky.calls) != 1 {
		t.Fatalf("first pass calls: ok %v ci %v", ok.calls, flaky.calls)
	}
	// Backing off: an immediate pass does not deliver again.
	if _, err := e.DispatchOutbox(ctx); err != nil || len(flaky.calls) != 1 {
		t.Fatalf("delivered during backoff: %v %v", flaky.calls, err)
	}
	restore := domain.Now
	defer func() { domain.Now = restore }()
	domain.Now = func() time.Time { return restore().Add(time.Hour) }
	if n, err := e.DispatchOutbox(ctx); err != nil || n != 1 {
		t.Fatalf("retry pass: settled %d %v", n, err)
	}
	if len(ok.calls) != 1 {
		t.Fatalf("acknowledged sink got the notification again: %v", ok.calls)
	}
	if len(flaky.calls) != 2 || flaky.calls[0] != flaky.calls[1] {
		t.Fatalf("retry must reuse the delivery id: %v", flaky.calls)
	}
	if m := flaky.msgs[0]; m.Campaign != c.ID || m.State != domain.StateCompleted || m.Verdict != domain.VerdictModelOnly {
		t.Fatalf("message: %+v", m)
	}
	if n := len(outboxRecs(t, e, OutboxDelivered)); n != 1 {
		t.Fatalf("delivered rows: %d", n)
	}

	// A consumer that never recovers: dead after MaxOutboxAttempts, and audited.
	dead := &recordingSink{name: "down", fail: 1 << 30}
	e.Sinks = []OutboxSink{dead}
	c2 := putCampaign(t, e, &Campaign{State: domain.StateVerifying, Mode: "model"})
	if _, err := e.finish(ctx, c2, domain.StateFailed, domain.VerdictInfraError, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxOutboxAttempts; i++ {
		step := time.Duration(i+2) * time.Hour
		domain.Now = func() time.Time { return restore().Add(step) }
		if _, err := e.DispatchOutbox(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(dead.calls) != MaxOutboxAttempts || len(outboxRecs(t, e, OutboxDead)) != 1 {
		t.Fatalf("dead letter: %d calls, %d dead", len(dead.calls), len(outboxRecs(t, e, OutboxDead)))
	}
	audits, _, _ := e.Store.List(ctx, storage.KindAudit, testProject, storage.ListQuery{})
	found := false
	for _, a := range audits {
		var d map[string]any
		if a.Decode(&d) == nil && d["action"] == "outbox.dead" {
			found = true
		}
	}
	if !found {
		t.Fatal("dead notification not audited")
	}
}

// RL-NFR-09: two dispatchers racing for the same record deliver it once (claim by compare-and-swap).
func TestDispatchOutboxConcurrentDispatchersDeliverOnce(t *testing.T) {
	e := bareEngine(t)
	sink := &recordingSink{name: "ci"}
	e.Sinks = []OutboxSink{sink}
	c := putCampaign(t, e, &Campaign{State: domain.StateVerifying, Mode: "model"})
	if _, err := e.finish(context.Background(), c, domain.StateCompleted, domain.VerdictModelOnly, nil); err != nil {
		t.Fatal(err)
	}
	other := &Engine{Store: e.Store, CAS: e.CAS, Worker: "other-worker", LeaseTTL: e.LeaseTTL, Sinks: e.Sinks}
	var wg sync.WaitGroup
	for _, x := range []*Engine{e, other} {
		wg.Add(1)
		go func(x *Engine) {
			defer wg.Done()
			_, _ = x.DispatchOutbox(context.Background())
		}(x)
	}
	wg.Wait()
	if len(sink.calls) != 1 {
		t.Fatalf("delivered %d times", len(sink.calls))
	}
}
