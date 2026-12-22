package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// bareFaultEngine is bareEngine with its store and CAS routed through one faultPlan (record mode).
func bareFaultEngine(t *testing.T) (*Engine, *faultPlan) {
	t.Helper()
	e := bareEngine(t)
	p := &faultPlan{record: true, seen: map[string]bool{}}
	e.Store = faultStore{Store: e.Store, p: p}
	e.CAS = faultCAS{CAS: e.CAS, p: p}
	return e, p
}

// recordSites runs phase in record mode and returns the distinct storage call sites it made.
func recordSites(t *testing.T, p *faultPlan, phase func()) []string {
	t.Helper()
	p.mu.Lock()
	p.record, p.target, p.match, p.fired = true, "", [2]string{}, false
	p.seen, p.order = map[string]bool{}, nil
	p.mu.Unlock()
	phase()
	p.mu.Lock()
	defer p.mu.Unlock()
	sites := append([]string(nil), p.order...)
	sort.Strings(sites)
	if len(sites) == 0 {
		t.Fatal("no storage call sites recorded")
	}
	return sites
}

// approveRelease approves every approvable of the release and returns the first failure.
func approveRelease(e *Engine, rel *Release) error {
	var first error
	for _, a := range rel.Resolved.Approvables {
		if err := e.Approve(context.Background(), testProject, a.Resource, a.Digest, "reviewer@example.test", "ok"); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func projectCampaigns(t *testing.T, e *Engine) []*Campaign {
	t.Helper()
	recs, _, err := e.Store.List(context.Background(), storage.KindCampaign, testProject, storage.ListQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var out []*Campaign
	for _, r := range recs {
		var c Campaign
		if err := r.Decode(&c); err != nil {
			t.Fatal(err)
		}
		out = append(out, &c)
	}
	return out
}

// RL-FR-26, RL-NFR-09, RL-NFR-10, RL-NFR-17: every store and CAS call of a submission (Start and the
// approvals that release it) is failed once, one call site per subtest. A fault never queues a
// campaign whose required approvals are not all stored, and once the fault is gone the approvals and
// the reaper settle every campaign: QUEUED, or FAILED without a pass; none is left in
// DRAFT/VALIDATING/WAITING_APPROVAL.
func TestAdmissionSettlesAfterAnyStorageFault(t *testing.T) {
	ctx := context.Background()
	submit := func(e *Engine, rel *Release) {
		_, _, _ = e.Start(ctx, testProject, rel.ID, Options{Mode: "model"}, "dev")
		_ = approveRelease(e, rel)
	}
	e, p := bareFaultEngine(t)
	rel := importWarehouse(t, e)
	sites := recordSites(t, p, func() { submit(e, rel) })
	if cs := projectCampaigns(t, e); len(cs) != 1 || cs[0].State != domain.StateQueued {
		t.Fatalf("baseline submission: %+v", cs)
	}
	t.Logf("%d storage call sites", len(sites))
	for i, site := range sites {
		t.Run(fmt.Sprintf("site%03d", i), func(t *testing.T) {
			t.Parallel()
			e, p := bareFaultEngine(t)
			rel := importWarehouse(t, e)
			pol := policy.Builtin()
			p.arm(site)
			submit(e, rel)
			p.arm("")
			for _, c := range projectCampaigns(t, e) {
				if c.State != domain.StateQueued {
					continue
				}
				for _, a := range rel.Resolved.Approvables {
					if pol.RequiresApproval(a.Class) && !excludedInvariant(rel, strings.TrimPrefix(a.Resource, "invariant:")) && !e.approved(ctx, testProject, a) {
						t.Fatalf("fault at %s queued campaign %s without approval of %s", site, c.ID, a.Resource)
					}
				}
			}
			if err := approveRelease(e, rel); err != nil {
				t.Fatal(err)
			}
			e.LeaseTTL = time.Nanosecond
			time.Sleep(2 * time.Millisecond)
			e.reap(ctx)
			e.LeaseTTL = 30 * time.Second
			for _, c := range projectCampaigns(t, e) {
				switch {
				case c.State == domain.StateQueued:
				case c.State == domain.StateFailed && c.Verdict != domain.VerdictTestedPass && c.Error != nil:
				default:
					t.Fatalf("fault at %s left campaign %s in %s (%s)", site, c.ID, c.State, c.Verdict)
				}
			}
		})
	}
}

// RL-FR-34, RL-NFR-17: every store and CAS call of an artifact deletion is failed once. Whatever
// failed, repeating the deletion completes it: result, traces and bundle archive are gone from the
// CAS, the bundle is revoked, evidence records and event data are removed, nothing is pending, and
// the plan is kept.
func TestArtifactDeletionCompletesAfterAnyStorageFault(t *testing.T) {
	ctx := context.Background()
	e, p := bareFaultEngine(t)
	c, _ := evidenceCampaign(t, e, importWarehouse(t, e))
	sites := recordSites(t, p, func() {
		if _, err := e.DeleteArtifacts(ctx, testProject, c.ID, "dev", "baseline"); err != nil {
			t.Fatal(err)
		}
	})
	for i, site := range sites {
		t.Run(fmt.Sprintf("site%03d", i), func(t *testing.T) {
			e, p := bareFaultEngine(t)
			c, refs := evidenceCampaign(t, e, importWarehouse(t, e))
			p.arm(site)
			_, _ = e.DeleteArtifacts(ctx, testProject, c.ID, "dev", "gdpr")
			p.arm("")
			got, err := e.DeleteArtifacts(ctx, testProject, c.ID, "dev", "gdpr")
			if err != nil {
				t.Fatalf("repeated deletion after a fault at %s: %v", site, err)
			}
			if got.ArtifactsDeleted == nil || len(got.ArtifactsDeleted.Pending) != 0 || got.ResultDigest != "" || got.BundleID != "" {
				t.Fatalf("deletion incomplete after a fault at %s: %+v", site, got.ArtifactsDeleted)
			}
			for _, k := range []string{"result", "trace", "zip"} {
				if ok, _ := e.CAS.Has(ctx, refs[k]); ok {
					t.Fatalf("%s blob kept after a fault at %s", k, site)
				}
			}
			if ok, _ := e.CAS.Has(ctx, refs["plan"]); !ok {
				t.Fatal("plan deleted")
			}
			assertRevoked(t, e, "bdl_"+c.ID)
			if recs, _, _ := e.Store.List(ctx, storage.KindCandidateRun, testProject, storage.ListQuery{Parent: c.ID}); len(recs) != 0 {
				t.Fatalf("%d evidence records kept", len(recs))
			}
			evs, _ := e.Store.Events(ctx, testProject, c.ID, 0, 0)
			b, _ := json.Marshal(evs)
			if strings.Contains(string(b), "customer@example.com") {
				t.Fatalf("event data kept after a fault at %s", site)
			}
		})
	}
}

// RL-NFR-09, RL-NFR-17: every store call of an outbox dispatch is failed once. The notification is
// still delivered to every sink at least once by a later pass and the record ends DELIVERED.
func TestOutboxDeliversAfterAnyStorageFault(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*Engine, *faultPlan, []*recordingSink, *Campaign) {
		e, p := bareFaultEngine(t)
		sinks := []*recordingSink{{name: "ci"}, {name: "audit"}}
		e.Sinks = []OutboxSink{sinks[0], sinks[1]}
		c := putCampaign(t, e, &Campaign{State: domain.StateVerifying, Mode: "model"})
		if _, err := e.finish(ctx, c, domain.StateCompleted, domain.VerdictModelOnly, nil); err != nil {
			t.Fatal(err)
		}
		return e, p, sinks, c
	}
	e, p, _, _ := setup(t)
	sites := recordSites(t, p, func() {
		if n, err := e.DispatchOutbox(ctx); err != nil || n != 1 {
			t.Fatalf("baseline dispatch: %d %v", n, err)
		}
	})
	restore := domain.Now
	defer func() { domain.Now = restore }()
	for i, site := range sites {
		t.Run(fmt.Sprintf("site%03d", i), func(t *testing.T) {
			domain.Now = restore
			e, p, sinks, c := setup(t)
			p.arm(site)
			_, _ = e.DispatchOutbox(ctx)
			p.arm("")
			// Past any claim or backoff of the faulted pass.
			domain.Now = func() time.Time { return restore().Add(time.Hour) }
			if _, err := e.DispatchOutbox(ctx); err != nil {
				t.Fatal(err)
			}
			domain.Now = restore
			if n := len(outboxRecs(t, e, OutboxDelivered)); n != 1 {
				t.Fatalf("fault at %s: %d delivered records", site, n)
			}
			for _, s := range sinks {
				got := false
				for _, m := range s.msgs {
					got = got || m.Campaign == c.ID
				}
				if !got {
					t.Fatalf("fault at %s: sink %s never received campaign %s", site, s.name, c.ID)
				}
			}
		})
	}
}

// conflictStore loses every compare-and-swap, as under unbounded contention.
type conflictStore struct{ storage.Store }

func (conflictStore) Update(context.Context, storage.Record, int64) (storage.Record, error) {
	return storage.Record{}, storage.ErrConflict
}

func (conflictStore) Commit(context.Context, storage.Batch) (storage.Record, error) {
	return storage.Record{}, storage.ErrConflict
}

// RL-NFR-09, RL-NFR-01: optimistic-concurrency loops give up with CONFLICT after a bounded number of
// lost compare-and-swaps instead of spinning forever or reporting success.
func TestOptimisticConcurrencyGivesUp(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	r := testRun(t, e, rel)
	if err := r.packageBundle(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{slotsID(testProject), labSlotsID(testProject)} {
		rec, err := storage.NewRecord(storage.KindQuota, testProject, id, map[string]any{"holders": map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Store.Put(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	inner := e.Store
	e.Store = conflictStore{inner}
	if _, err := e.mutate(ctx, testProject, c.ID, func(*Campaign) error { return nil }); !storage.IsConflict(err) {
		t.Fatalf("mutate: %v", err)
	}
	if err := e.revokeBundle(ctx, testProject, r.c.BundleID, "x"); !storage.IsConflict(err) {
		t.Fatalf("revokeBundle: %v", err)
	}
	if _, err := e.updateSlots(ctx, testProject, func(*projectSlots) bool { return true }); !storage.IsConflict(err) {
		t.Fatalf("updateSlots: %v", err)
	}
	if _, err := e.updateLabSlots(ctx, testProject, func(*labSlots) bool { return true }); !storage.IsConflict(err) {
		t.Fatalf("updateLabSlots: %v", err)
	}
	e.Store = inner
	if got := get(t, e, c.ID); got.State != domain.StateQueued {
		t.Fatalf("state %s", got.State)
	}
	if _, _, err := e.Bundle(ctx, testProject, r.c.BundleID); err != nil {
		t.Fatalf("bundle revoked although every write conflicted: %v", err)
	}
}

// RL-NFR-01, domain state machine: an illegal transition is refused and leaves the campaign as is.
func TestIllegalTransitionRefused(t *testing.T) {
	e := bareEngine(t)
	c := &Campaign{State: domain.StateCompleted}
	wantCode(t, e.transition(context.Background(), c, domain.StateModeling, "restart"), domain.CodeConflict)
	if c.State != domain.StateCompleted || len(c.History) != 0 {
		t.Fatalf("state %s history %+v", c.State, c.History)
	}
}

// RL-NFR-10: revalidate reports a missing campaign, leaves a validation that is still in flight (not
// stale) alone, and keeps a campaign waiting for inputs that are still missing; the reaper only
// revalidates stale drafts.
func TestRevalidateAndReapEdges(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	if _, err := e.Revalidate(ctx, testProject, "cmp_missing"); !storage.IsNotFound(err) {
		t.Fatalf("missing campaign: %v", err)
	}
	inflight := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateValidating, Mode: "model"})
	if got, err := e.Revalidate(ctx, testProject, inflight.ID); err != nil || got.State != domain.StateValidating || len(got.History) != 0 {
		t.Fatalf("in-flight validation touched: %+v %v", got, err)
	}
	waiting, _, err := e.Start(ctx, testProject, rel.ID, Options{}, "dev") // full: images are not pinned
	if err != nil || waiting.State != domain.StateWaitingInput {
		t.Fatalf("start: %+v %v", waiting, err)
	}
	if got, err := e.Revalidate(ctx, testProject, waiting.ID); err != nil || got.State != domain.StateWaitingInput {
		t.Fatalf("waiting campaign: %+v %v", got, err)
	}
	draft := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateDraft, Mode: "model"})
	e.reap(ctx)
	if get(t, e, draft.ID).State != domain.StateDraft || get(t, e, inflight.ID).State != domain.StateValidating {
		t.Fatal("reaper revalidated fresh records")
	}
	e.LeaseTTL = time.Nanosecond
	time.Sleep(2 * time.Millisecond)
	e.reap(ctx)
	e.LeaseTTL = 30 * time.Second
	for _, id := range []string{draft.ID, inflight.ID} {
		if st := get(t, e, id).State; st != domain.StateWaitingApproval {
			t.Fatalf("stale record %s not revalidated: %s", id, st)
		}
	}
}

// RL-FR-22: a result document that is gone from the CAS is an error, never an empty result; recovery
// trials cannot start from a campaign whose result is unreadable.
func TestUnreadableResult(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateCompleted, Mode: "full", ResultDigest: "sha256:" + strings.Repeat("c", 64)})
	if res, err := e.Result(ctx, c); err == nil {
		t.Fatalf("result %+v", res)
	}
	if _, err := e.StartRecoveryTrials(ctx, testProject, c.ID, "cand-1", nil, "", "dev"); err == nil {
		t.Fatal("trials started from an unreadable result")
	}
}

// RL-FR-25: without a selected candidate the gate input carries no recovery verdicts and the strict
// gate blocks.
func TestCampaignGateInputWithoutSelection(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateCompleted, Mode: "model"})
	pol, in, err := e.CampaignGateInput(context.Background(), c, &Result{Verdict: domain.VerdictModelOnly})
	if err != nil {
		t.Fatal(err)
	}
	if in.Verdict != domain.VerdictModelOnly || len(in.Recovery) != 0 || in.ForwardOnlyOK {
		t.Fatalf("gate input %+v", in)
	}
	if d := pol.Decide(in); d.Passed {
		t.Fatalf("MODEL_ONLY passed the gate: %+v", d)
	}
}

// RL-NFR-14: a replay campaign whose bundle key is in the configured trust list can be retried even
// on an engine without its own signing key.
func TestRetryReplayTrustedWithoutOwnSigner(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateFailed, Verdict: domain.VerdictInfraError, Mode: "model",
		Replay: &ReplaySpec{Bundle: "bdl_x", KeyID: "ed25519:trusted"}})
	e.Signer = nil
	e.TrustedKeys = func() []string { return []string{"ed25519:trusted"} }
	nc, err := e.Retry(ctx, testProject, c.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if nc.RetryOf != c.ID || nc.Attempt != 2 || nc.Replay == nil || nc.Replay.KeyID != "ed25519:trusted" {
		t.Fatalf("retry %+v", nc)
	}
	e.TrustedKeys = nil
	_, err = e.Retry(ctx, testProject, c.ID+"x", "dev")
	if err == nil {
		t.Fatal("retry of a missing campaign")
	}
}

// RL-NFR-10: a campaign found mid-run without any lease lost its worker; at the attempt cap it is
// failed as INFRA_ERROR instead of being requeued.
func TestClaimPoisonsLeaselessRunningCampaign(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StatePlanning, Mode: "model", Crashes: MaxAttempts - 1})
	got, err := e.claim(context.Background(), nil)
	if err != nil || got != nil {
		t.Fatalf("claimed %+v (%v)", got, err)
	}
	f := get(t, e, c.ID)
	if f.State != domain.StateFailed || f.Verdict != domain.VerdictInfraError || f.Error == nil || !strings.Contains(f.Error.Message, "not requeued again") {
		t.Fatalf("state %s verdict %s error %+v", f.State, f.Verdict, f.Error)
	}
}

// RL-NFR-10: the heartbeat cancels the run when the campaign record is gone or a cancel was
// requested, and extends the lease while it runs.
func TestHeartbeatCancelsOnGoneRecordOrCancelRequest(t *testing.T) {
	ctx := context.Background()
	beat := func(t *testing.T, e *Engine, c *Campaign) {
		t.Helper()
		hctx, cancel := context.WithCancel(ctx)
		defer cancel()
		cancelled := make(chan struct{})
		go e.heartbeat(hctx, c, func() { close(cancelled); cancel() })
		select {
		case <-cancelled:
		case <-time.After(5 * time.Second):
			t.Fatal("heartbeat did not cancel the run")
		}
	}
	t.Run("record gone", func(t *testing.T) {
		e := bareEngine(t)
		e.LeaseTTL = 30 * time.Millisecond
		c := putCampaign(t, e, &Campaign{State: domain.StatePlanning, Mode: "model", Lease: &Lease{Worker: e.Worker, Until: domain.Now().Add(time.Minute)}})
		if err := e.Store.Delete(ctx, storage.KindCampaign, testProject, c.ID); err != nil {
			t.Fatal(err)
		}
		beat(t, e, c)
	})
	t.Run("cancel requested", func(t *testing.T) {
		e := bareEngine(t)
		e.LeaseTTL = 30 * time.Millisecond
		until := domain.Now().Add(10 * time.Millisecond)
		c := putCampaign(t, e, &Campaign{State: domain.StatePlanning, Mode: "model", CancelRequested: true, Lease: &Lease{Worker: e.Worker, Until: until}})
		mem := *c
		mem.Lease = nil // the in-memory copy may lack the lease; the stored one is fenced
		beat(t, e, &mem)
		if got := get(t, e, c.ID); got.Lease == nil || !got.Lease.Until.After(until) {
			t.Fatalf("lease not extended before the cancel: %+v", got.Lease)
		}
	})
}

// racingCampaignStore inserts a concurrent request's campaign with the same idempotency key just
// before this request's insert.
type racingCampaignStore struct {
	storage.Store
	rival string
}

func (s *racingCampaignStore) Put(ctx context.Context, r storage.Record) error {
	if r.Kind == storage.KindCampaign && r.Key != "" && s.rival == "" {
		var c Campaign
		if err := r.Decode(&c); err != nil {
			return err
		}
		c.ID = domain.NewID("cmp")
		rec, err := storage.NewRecord(storage.KindCampaign, r.Project, c.ID, c)
		if err != nil {
			return err
		}
		rec.Status, rec.Key, rec.Parent = r.Status, r.Key, r.Parent
		if err := s.Store.Put(ctx, rec); err != nil {
			return err
		}
		s.rival = c.ID
	}
	return s.Store.Put(ctx, r)
}

// RL-NFR-09: two submissions with the same idempotency key racing to insert yield one campaign: the
// loser returns the winner's campaign as not created.
func TestStartIdempotencyKeyInsertRace(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	rs := &racingCampaignStore{Store: e.Store}
	e.Store = rs
	c, created, err := e.Start(context.Background(), testProject, rel.ID, Options{Mode: "model", IdempotencyKey: "race"}, "dev")
	if err != nil || created || rs.rival == "" || c.ID != rs.rival {
		t.Fatalf("got %+v created=%v rival=%s err=%v", c, created, rs.rival, err)
	}
	if n := len(projectCampaigns(t, e)); n != 1 {
		t.Fatalf("%d campaigns for one idempotency key", n)
	}
}

// RL-NFR-08: a keyed submission refused for a full backlog stores nothing and returns RESOURCE_LIMIT.
func TestAdmissionRefusedWithIdempotencyKey(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	e.MaxQueuedPerProject = 1
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	_, _, err := e.Start(context.Background(), testProject, rel.ID, Options{Mode: "model", IdempotencyKey: "late"}, "dev")
	wantCode(t, err, domain.CodeResourceLimit)
	if _, gerr := e.Store.GetByKey(context.Background(), storage.KindCampaign, testProject, "late"); !storage.IsNotFound(gerr) {
		t.Fatalf("refused submission stored: %v", gerr)
	}
}

// RL-NFR-08, RL-NFR-09: queue limits are clamped to the hard maximum, outbox backoff is capped at
// ten minutes, and queue statistics and the outbox dispatcher report a store that cannot list
// projects.
func TestQueueAndOutboxLimits(t *testing.T) {
	e := bareEngine(t)
	for in, want := range map[int]int{0: policy.DefaultQueuedCampaigns, 5: 5, policy.HardMaxQueuedCampaigns + 1: policy.HardMaxQueuedCampaigns} {
		e.MaxQueuedPerProject = in
		if got := e.QueueLimit(); got != want {
			t.Fatalf("QueueLimit(%d) = %d, want %d", in, got, want)
		}
	}
	for n, want := range map[int]time.Duration{0: time.Second, 3: 8 * time.Second, 20: 10 * time.Minute} {
		if got := outboxBackoff(n); got != want {
			t.Fatalf("outboxBackoff(%d) = %s, want %s", n, got, want)
		}
	}
	boom := errors.New("store unavailable")
	e.Store = &opFaultStore{Store: e.Store, fail: map[string]error{"ListAllProjects": boom}}
	if _, err := e.QueueStats(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("QueueStats: %v", err)
	}
	if _, err := e.DispatchOutbox(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("DispatchOutbox: %v", err)
	}
	var none *Release
	if none.IsReplay() {
		t.Fatal("nil release is a replay")
	}
}
