package campaign

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

var passingGate = policy.GateDecision{Passed: true, ExitCode: policy.ExitOK, Mode: "strict", Outcome: "TESTED_PASS", Reason: "test"}

// crashedAfterPackaging stores a passing result and a signed bundle, then leaves the campaign in
// PACKAGING with an expired lease: the worker died before finish(COMPLETED).
func crashedAfterPackaging(t *testing.T, e *Engine, crashes int) (*Campaign, string) {
	t.Helper()
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	id := "cand-1"
	r.res.Verdict, r.res.SelectedCandidate, r.res.Gate = domain.VerdictTestedPass, &id, passingGate
	if err := r.storeAndPackage(ctx); err != nil {
		t.Fatal(err)
	}
	bid := r.c.BundleID
	if bid == "" || r.c.ResultDigest == "" || r.c.Summary == nil || !r.c.Summary.Gate.Passed {
		t.Fatalf("fixture: bundle %q result %q summary %+v", bid, r.c.ResultDigest, r.c.Summary)
	}
	c, err := e.mutate(ctx, testProject, r.c.ID, func(x *Campaign) error {
		x.State, x.Crashes = domain.StatePackaging, crashes
		x.Lease.Until = domain.Now().Add(-time.Minute)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return c, bid
}

// assertNoStalePass checks that the campaign no longer references the crashed attempt's passing result
// or bundle, and that the bundle is not served.
func assertNoStalePass(t *testing.T, e *Engine, id, bid string) *Campaign {
	t.Helper()
	ctx := context.Background()
	c := get(t, e, id)
	if c.BundleID != "" {
		t.Fatalf("stale bundle %s still linked", c.BundleID)
	}
	if c.Summary != nil {
		if p, _ := c.Summary.Gate.StrictResult(); p {
			t.Fatalf("stale passing summary kept: %+v", c.Summary)
		}
	}
	if c.ResultDigest != "" {
		res, err := e.Result(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		if p, _ := res.Gate.StrictResult(); p || res.Verdict == domain.VerdictTestedPass {
			t.Fatalf("stale passing result kept: %s %+v", res.Verdict, res.Gate)
		}
	}
	if p, code := policy.CampaignGate(c.State, c.Verdict, summaryGate(c)); p || code == policy.ExitOK {
		t.Fatalf("campaign gate passes: %v %d", p, code)
	}
	if _, _, err := e.Bundle(ctx, testProject, bid); err == nil {
		t.Fatalf("bundle %s of the crashed attempt is still served", bid)
	}
	return c
}

func summaryGate(c *Campaign) *policy.GateDecision {
	if c.Summary == nil {
		return nil
	}
	return &c.Summary.Gate
}

func assertRevoked(t *testing.T, e *Engine, bid string) {
	t.Helper()
	rec, err := e.Store.Get(context.Background(), storage.KindBundle, testProject, bid)
	if err != nil {
		t.Fatal(err)
	}
	var br BundleRecord
	if err := rec.Decode(&br); err != nil {
		t.Fatal(err)
	}
	if br.Revoked == "" {
		t.Fatalf("bundle %s not revoked", bid)
	}
}

// RL-FR-22, RL-FR-26, RL-NFR-10: a requeue after a crash in PACKAGING drops the crashed attempt's passing
// result and bundle link; when the new attempt then fails before it has a result, the FAILED campaign
// carries no passing gate and the orphaned bundle is revoked.
func TestRequeueAfterPackagingCrashClearsStaleResult(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	c, bid := crashedAfterPackaging(t, e, 0)
	got, err := e.claim(ctx, &c.ID)
	if err != nil || got == nil {
		t.Fatalf("requeue: %v %v", got, err)
	}
	if got.ResultDigest != "" || got.Summary != nil || got.BundleID != "" {
		t.Fatalf("requeued campaign keeps the crashed attempt's result: %q %+v %q", got.ResultDigest, got.Summary, got.BundleID)
	}
	if _, _, err := e.Bundle(ctx, testProject, bid); err == nil {
		t.Fatal("an unlinked bundle is served while the campaign runs again")
	}
	// The new attempt fails early (planner or materialize error): no r.res exists.
	r := &run{e: e, c: got, started: domain.Now(), fence: fence{worker: e.Worker, attempt: got.Attempt}}
	e.afterRun(ctx, ctx, r, errors.New("planner failed"))
	x := assertNoStalePass(t, e, c.ID, bid)
	if x.State != domain.StateFailed {
		t.Fatalf("state %s", x.State)
	}
	assertRevoked(t, e, bid)
}

// RL-FR-22, RL-FR-26, RL-NFR-10: the poison path (lease lost MaxAttempts times) never keeps a passing
// result of an earlier attempt on the FAILED/INFRA_ERROR campaign.
func TestPoisonClearsStaleResult(t *testing.T) {
	e := bareEngine(t)
	c, bid := crashedAfterPackaging(t, e, MaxAttempts-1)
	got, err := e.claim(context.Background(), &c.ID)
	if err != nil || got != nil {
		t.Fatalf("poison campaign claimed: %v %v", got, err)
	}
	x := assertNoStalePass(t, e, c.ID, bid)
	if x.State != domain.StateFailed || x.Verdict != domain.VerdictInfraError {
		t.Fatalf("state %s verdict %s", x.State, x.Verdict)
	}
	assertRevoked(t, e, bid)
}

// RL-FR-22, RL-FR-26: Cancel of a campaign whose worker died after packaging finishes it CANCELLED without
// the passing result and with the bundle revoked.
func TestCancelExpiredLeaseClearsStaleResult(t *testing.T) {
	e := bareEngine(t)
	c, bid := crashedAfterPackaging(t, e, 0)
	if _, err := e.Cancel(context.Background(), testProject, c.ID, "dev"); err != nil {
		t.Fatal(err)
	}
	x := assertNoStalePass(t, e, c.ID, bid)
	if x.State != domain.StateCancelled {
		t.Fatalf("state %s", x.State)
	}
	assertRevoked(t, e, bid)
}

// RL-FR-22, RL-FR-26: a CANCELLING campaign whose worker died is finished by claim without the passing result.
func TestClaimCancellingClearsStaleResult(t *testing.T) {
	e := bareEngine(t)
	c, bid := crashedAfterPackaging(t, e, 0)
	if _, err := e.mutate(context.Background(), testProject, c.ID, func(x *Campaign) error {
		x.State, x.CancelRequested = domain.StateCancelling, true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := e.claim(context.Background(), &c.ID); err != nil || got != nil {
		t.Fatalf("cancelling campaign claimed: %v %v", got, err)
	}
	x := assertNoStalePass(t, e, c.ID, bid)
	if x.State != domain.StateCancelled {
		t.Fatalf("state %s", x.State)
	}
	assertRevoked(t, e, bid)
}

// RL-NFR-10: a lease that expires while the campaign is still QUEUED (worker died in GetRelease or
// materialize) is a crash: it counts toward MaxAttempts and the re-claim gets a new attempt (fence).
func TestQueuedLeaseExpiryCountsCrash(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	ctx := context.Background()
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", Attempt: 1,
		Lease: &Lease{Worker: "dead", Until: domain.Now().Add(-time.Minute)}})
	got, err := e.claim(ctx, &c.ID)
	if err != nil || got == nil {
		t.Fatalf("claim: %v %v", got, err)
	}
	if got.Crashes != 1 || got.Attempt != 2 {
		t.Fatalf("crashes %d attempt %d", got.Crashes, got.Attempt)
	}
	// A fresh QUEUED campaign (no lease yet) is not a crash.
	f := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	if got, err := e.claim(ctx, &f.ID); err != nil || got == nil || got.Crashes != 0 || got.Attempt != 1 {
		t.Fatalf("fresh claim: %v %+v", err, got)
	}
	p := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", Attempt: 3, Crashes: MaxAttempts - 1,
		Lease: &Lease{Worker: "dead", Until: domain.Now().Add(-time.Minute)}})
	if got, err := e.claim(ctx, &p.ID); err != nil || got != nil {
		t.Fatalf("poison QUEUED campaign re-claimed: %v %+v", err, got)
	}
	if x := get(t, e, p.ID); x.State != domain.StateFailed || x.Verdict != domain.VerdictInfraError {
		t.Fatalf("state %s verdict %s", x.State, x.Verdict)
	}
}

// RL-NFR-01: a QUEUED campaign that another worker already claimed (live lease, before its first stage)
// counts toward maxConcurrentCampaigns.
func TestConcurrentCapCountsClaimedQueued(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", ConcurrencyLimit: 1,
		Lease: &Lease{Worker: "other", Until: domain.Now().Add(time.Minute)}})
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", ConcurrencyLimit: 1})
	if got, err := e.claim(context.Background(), nil); err != nil || got != nil {
		t.Fatalf("claimed %+v beyond the cap (err %v)", got, err)
	}
}

// RL-NFR-01: two workers that count the project at the same time cannot both claim under a cap of 1:
// the per-project slot record is reserved with compare-and-swap. A finished campaign frees its slot.
func TestConcurrentCapAtomic(t *testing.T) {
	a := bareEngine(t)
	rel := importWarehouse(t, a)
	b := &Engine{Store: a.Store, CAS: a.CAS, Signer: a.Signer, Worker: "worker-b", LeaseTTL: a.LeaseTTL, WorkDir: a.WorkDir, Version: "test"}
	c1 := putCampaign(t, a, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", ConcurrencyLimit: 1})
	c2 := putCampaign(t, a, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", ConcurrencyLimit: 1})
	ctx := context.Background()
	var bGot *Campaign
	var once sync.Once
	a.testHookClaimCounted = func() {
		once.Do(func() {
			var err error
			if bGot, err = b.claim(ctx, &c2.ID); err != nil || bGot == nil {
				t.Errorf("worker b: %v %v", bGot, err)
			}
		})
	}
	aGot, err := a.claim(ctx, &c1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if aGot != nil && bGot != nil {
		t.Fatalf("both workers claimed under a cap of 1: %s and %s", aGot.ID, bGot.ID)
	}
	a.testHookClaimCounted = nil
	if bGot == nil {
		t.Fatal("worker b did not claim")
	}
	// Finishing b's campaign frees the slot for c1.
	if _, err := b.finishF(ctx, bGot, domain.StateFailed, domain.VerdictInconclusive, nil, fence{worker: b.Worker, attempt: bGot.Attempt}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.claim(ctx, &c1.ID); err != nil || got == nil {
		t.Fatalf("slot not released after finish: %v %v", got, err)
	}
}

// flakyStore fails the next n campaign updates with a transient (non-conflict) error.
type flakyStore struct {
	storage.Store
	fail atomic.Int32
}

func (s *flakyStore) Update(ctx context.Context, r storage.Record, v int64) (storage.Record, error) {
	if r.Kind == storage.KindCampaign && s.fail.Load() != 0 {
		if s.fail.Load() > 0 {
			s.fail.Add(-1)
		}
		return storage.Record{}, errors.New("transient store error")
	}
	return s.Store.Update(ctx, r, v)
}

// RL-NFR-10: a single transient store error in the heartbeat does not cancel the run; the heartbeat
// retries until the lease would actually expire, and only then gives the run up.
func TestHeartbeatRetriesTransientErrors(t *testing.T) {
	e := bareEngine(t)
	fs := &flakyStore{Store: e.Store}
	e.Store = fs
	e.LeaseTTL = 90 * time.Millisecond
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateModeling, Mode: "model",
		Lease: &Lease{Worker: e.Worker, Until: domain.Now().Add(90 * time.Millisecond)}})
	fs.fail.Store(1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.heartbeat(ctx, c, cancel); close(done) }()
	time.Sleep(300 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("one transient heartbeat error cancelled the run")
	}
	if x := get(t, e, c.ID); !x.Lease.Until.After(domain.Now()) {
		t.Fatalf("lease not extended after the transient error: %v", x.Lease.Until)
	}
	// Persistent errors: the run is given up once the lease has expired.
	fs.fail.Store(-1)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat kept the run although the lease could not be extended")
	}
	if ctx.Err() == nil {
		t.Fatal("run not cancelled after its lease expired")
	}
}

// RL-NFR-14, RL-T-02: retrying a replay campaign re-checks that the bundle's signing key is still trusted.
func TestRetryReplayRechecksTrust(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	ctx := context.Background()
	mk := func(key string) *Campaign {
		return putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateFailed, Verdict: domain.VerdictInfraError, Mode: "model",
			Replay: &ReplaySpec{Bundle: "bdl_x", Verdict: "MODEL_ONLY", KeyID: key}})
	}
	trusted := []string{"kid-1"}
	e.TrustedKeys = func() []string { return trusted }
	c := mk("kid-1")
	if _, err := e.Retry(ctx, testProject, c.ID, "dev"); err != nil {
		t.Fatalf("trusted replay retry refused: %v", err)
	}
	trusted = nil // the key was removed from ROLLOUTLAB_TRUSTED_KEYS
	c = mk("kid-1")
	if _, err := e.Retry(ctx, testProject, c.ID, "dev"); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("replay from an untrusted key retried: %v", err)
	}
	// A replay spec that does not record its signing key cannot be re-checked: refused.
	trusted = []string{"kid-1"}
	c = mk("")
	if _, err := e.Retry(ctx, testProject, c.ID, "dev"); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("replay without a key id retried: %v", err)
	}
	// Without a configured trust list only this engine's own signing key is trusted.
	e.TrustedKeys = nil
	c = mk(bundle.KeyID(e.Signer.Pub))
	if _, err := e.Retry(ctx, testProject, c.ID, "dev"); err != nil {
		t.Fatalf("own-key replay retry refused: %v", err)
	}
}

// RL-FR-26, RL-NFR-10: a worker that lost its lease stores no bundle and announces none.
func TestPackageBundleFencedBeforePut(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	r.res.Verdict = domain.VerdictTestedPass
	if _, err := e.mutate(ctx, testProject, r.c.ID, func(x *Campaign) error {
		x.Attempt = 2
		x.Lease = &Lease{Worker: "worker-b", Until: domain.Now().Add(time.Minute)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.packageBundle(ctx); !errors.Is(err, errLeaseLost) {
		t.Fatalf("packaging without the lease: %v", err)
	}
	if _, err := e.Store.GetByKey(ctx, storage.KindBundle, testProject, bundleKey(r.c.ID)); !storage.IsNotFound(err) {
		t.Fatalf("bundle stored without the lease: %v", err)
	}
	evs, _ := e.Store.Events(ctx, testProject, r.c.ID, 0, 100)
	for _, ev := range evs {
		if ev.Type == "bundle" {
			t.Fatal("bundle event emitted without the lease")
		}
	}
}

// RL-FR-26: when the bundle link is refused because the lease was lost after the bundle was stored, the
// just-stored bundle is revoked and no bundle event is emitted.
func TestPackageBundleLinkLostRevokes(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	r.res.Verdict = domain.VerdictTestedPass
	e.testHookBundleStored = func() {
		_, _ = e.mutate(ctx, testProject, r.c.ID, func(x *Campaign) error {
			x.Attempt = 2
			x.Lease = &Lease{Worker: "worker-b", Until: domain.Now().Add(time.Minute)}
			return nil
		})
	}
	if err := r.packageBundle(ctx); !errors.Is(err, errLeaseLost) {
		t.Fatalf("link without the lease: %v", err)
	}
	rec, err := e.Store.GetByKey(ctx, storage.KindBundle, testProject, bundleKey(r.c.ID))
	if err != nil {
		t.Fatal(err)
	}
	assertRevoked(t, e, rec.ID)
	evs, _ := e.Store.Events(ctx, testProject, r.c.ID, 0, 100)
	for _, ev := range evs {
		if ev.Type == "bundle" {
			t.Fatal("bundle event emitted although the link was refused")
		}
	}
}

// RL-NFR-10: RunToCompletion returns when its context expires even if the running campaign does not
// observe the context (a CLI run with --timeout must not hang).
func TestRunToCompletionReturnsWhenRunIgnoresContext(t *testing.T) {
	e := bareEngine(t)
	e.StopGrace = 50 * time.Millisecond
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	block, exited := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		// Let the abandoned run end (it returns at once) before the temp dirs are removed.
		close(block)
		<-exited
		time.Sleep(50 * time.Millisecond)
	})
	e.testHookPipelineStart = func() error {
		<-block
		close(exited)
		return context.Canceled
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := e.RunToCompletion(ctx, c.Project, c.ID)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want deadline exceeded, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunToCompletion hung after its context expired")
	}
}

// RL-NFR-01: two workers racing for the SAME campaign under a cap of 1. Worker a counts the project, then
// worker b claims the first queued campaign. Worker a, still on its stale listing, must neither take over
// b's slot holder nor release it after losing the lease save, and so must not claim the other queued
// campaign beside it.
func TestConcurrentCapSameCampaignRace(t *testing.T) {
	a := bareEngine(t)
	rel := importWarehouse(t, a)
	b := &Engine{Store: a.Store, CAS: a.CAS, Signer: a.Signer, Worker: "worker-b", LeaseTTL: a.LeaseTTL, WorkDir: a.WorkDir, Version: "test"}
	putCampaign(t, a, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", ConcurrencyLimit: 1})
	putCampaign(t, a, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", ConcurrencyLimit: 1})
	ctx := context.Background()
	var bGot *Campaign
	var once sync.Once
	a.testHookClaimCounted = func() {
		once.Do(func() {
			var err error
			if bGot, err = b.claim(ctx, nil); err != nil || bGot == nil {
				t.Errorf("worker b: %v %v", bGot, err)
			}
		})
	}
	aGot, err := a.claim(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bGot == nil {
		t.Fatal("worker b did not claim")
	}
	if aGot != nil {
		t.Fatalf("worker a claimed %s while b runs %s under a cap of 1", aGot.ID, bGot.ID)
	}
	// b's slot holder survived a's lost race.
	rec, err := a.Store.Get(ctx, storage.KindQuota, testProject, slotsID(testProject))
	if err != nil {
		t.Fatal(err)
	}
	var s projectSlots
	if err := rec.Decode(&s); err != nil {
		t.Fatal(err)
	}
	h, ok := s.Holders[bGot.ID]
	if !ok || h.Worker != b.Worker || h.Attempt != bGot.Attempt || len(s.Holders) != 1 {
		t.Fatalf("slot holders after the race: %+v", s.Holders)
	}
	// A later poll by a still sees the cap.
	a.testHookClaimCounted = nil
	if got, err := a.claim(ctx, nil); err != nil || got != nil {
		t.Fatalf("worker a claimed %+v beyond the cap (err %v)", got, err)
	}
}

// RL-NFR-01: a worker releases only its own slot holder: a release by another worker or another attempt
// of the same campaign, and an extend by a stale holder, leave the live holder untouched.
func TestReleaseSlotOnlyOwnHolder(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	c := &Campaign{ID: "cmp_slot", Project: testProject, Attempt: 2, ConcurrencyLimit: 1}
	until := domain.Now().Add(time.Minute)
	tok, ok, err := e.reserveSlot(ctx, c, nil, until)
	if err != nil || !ok || tok == "" {
		t.Fatalf("reserve: %q %v %v", tok, ok, err)
	}
	other := &Engine{Store: e.Store, Worker: "worker-x"}
	// Another worker cannot reserve, extend over, or release the live holder.
	if _, ok, err := other.reserveSlot(ctx, c, nil, until); err != nil || ok {
		t.Fatalf("second reservation of a held campaign: %v %v", ok, err)
	}
	other.extendSlot(ctx, c, until.Add(time.Hour))
	other.releaseOwnSlot(ctx, c.Project, c.ID, slotHolder{Worker: other.Worker, Attempt: c.Attempt})
	e.releaseOwnSlot(ctx, c.Project, c.ID, slotHolder{Worker: e.Worker, Attempt: c.Attempt - 1})
	e.releaseOwnSlot(ctx, c.Project, c.ID, slotHolder{Worker: e.Worker, Attempt: c.Attempt, Token: "not-mine"})
	holders := func() map[string]slotHolder {
		rec, err := e.Store.Get(ctx, storage.KindQuota, testProject, slotsID(testProject))
		if err != nil {
			t.Fatal(err)
		}
		var s projectSlots
		if err := rec.Decode(&s); err != nil {
			t.Fatal(err)
		}
		return s.Holders
	}
	h := holders()[c.ID]
	if h.Worker != e.Worker || h.Attempt != c.Attempt || h.Token != tok || !h.Until.Equal(until) {
		t.Fatalf("holder changed by a foreign release or extend: %+v", h)
	}
	e.releaseOwnSlot(ctx, c.Project, c.ID, slotHolder{Worker: e.Worker, Attempt: c.Attempt, Token: tok})
	if _, ok := holders()[c.ID]; ok {
		t.Fatal("own holder not released")
	}
}
