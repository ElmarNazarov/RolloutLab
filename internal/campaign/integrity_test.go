package campaign

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

const testProject = "demo-order"

// bareEngine is an engine without a planner: enough for state-machine, replay and packaging tests.
func bareEngine(t *testing.T) *Engine {
	t.Helper()
	st, _ := storage.NewMemStore("")
	cas, err := storage.NewFSCAS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := bundle.LoadOrCreateSigner(filepath.Join(t.TempDir(), "signing.key"))
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := storage.NewRecord(storage.KindProject, testProject, testProject, map[string]string{"name": "demo"})
	rec.Project = testProject
	if err := st.Put(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return &Engine{Store: st, CAS: cas, Signer: signer, Worker: "test-worker", LeaseTTL: 30 * time.Second, WorkDir: t.TempDir(), Version: "test"}
}

func importWarehouse(t *testing.T, e *Engine) *Release {
	t.Helper()
	rel, err := e.ImportRelease(context.Background(), testProject, "../../examples/warehouse", "release.yaml", "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

// putCampaign stores a campaign record directly (bypassing Start) in the given state.
func putCampaign(t *testing.T, e *Engine, c *Campaign) *Campaign {
	t.Helper()
	if c.ID == "" {
		c.ID = domain.NewID("cmp")
	}
	c.Project = testProject
	if c.Attempt == 0 {
		c.Attempt = 1
	}
	if c.History == nil {
		c.History = []Transition{}
	}
	c.CreatedAt, c.UpdatedAt = domain.Now(), domain.Now()
	rec, err := storage.NewRecord(storage.KindCampaign, testProject, c.ID, c)
	if err != nil {
		t.Fatal(err)
	}
	rec.Status, rec.Key, rec.Parent = string(c.State), c.IdempotencyKey, c.Release
	if err := e.Store.Put(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return c
}

func get(t *testing.T, e *Engine, id string) *Campaign {
	t.Helper()
	c, _, err := e.Get(context.Background(), testProject, id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// testRun builds a run owned by this worker for a campaign in VERIFYING, with a minimal result.
func testRun(t *testing.T, e *Engine, rel *Release) *run {
	t.Helper()
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateVerifying, Mode: "model",
		Lease: &Lease{Worker: e.Worker, Until: domain.Now().Add(time.Minute)}})
	r := &run{e: e, c: c, rel: rel, spec: rel.Resolved.Spec, pol: policy.Builtin(), started: domain.Now(),
		fence: fence{worker: e.Worker, attempt: c.Attempt},
		plan:  &compiler.PlanResult{IRDigest: "sha256:" + strings.Repeat("a", 64), EngineVersion: "test"}}
	r.res = &Result{ResultVersion: ResultVersion, CampaignID: c.ID, Project: c.Project, Release: c.Release, State: domain.StateVerifying,
		Verdict: domain.VerdictModelOnly, Candidates: []CandidateResult{}, NegativeControl: "NOT_RUN",
		Coverage: Coverage{Model: "MODEL_CHECKED", Statement: "test"}, Digests: map[string]string{}}
	r.res.Gate = r.pol.Decide(policy.GateInput{Verdict: r.res.Verdict, SignatureValid: true, ScopeMatches: true})
	return r
}

// ---------- verdict integrity ----------

// RL-FR-22, RL-NFR-10, RL-T-09: wall-clock budget exhaustion before the gate ran must not store a
// zero gate (exit 0); the stored result is INCONCLUSIVE with a blocking gate and no selected candidate.
func TestBudgetExhaustedRecomputesGate(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	r.res.Gate = policy.GateDecision{} // deadline hit before decide()
	e.afterRun(context.Background(), context.Background(), r, context.DeadlineExceeded)
	c := get(t, e, r.c.ID)
	if c.State != domain.StateBudgetExhausted || c.Verdict != domain.VerdictInconclusive {
		t.Fatalf("state %s verdict %s", c.State, c.Verdict)
	}
	res, err := e.Result(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Gate.Passed || res.Gate.ExitCode != policy.ExitInconclusive || res.SelectedCandidate != nil || c.Summary.Gate.ExitCode != policy.ExitInconclusive {
		t.Fatalf("budget-exhausted gate not blocking: %+v sel=%v", res.Gate, res.SelectedCandidate)
	}
}

// RL-FR-22: a deadline (or cancel) after decide() produced TESTED_PASS must not leave a passing gate.
func TestOverrideAfterPassClearsGate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
		state  domain.CampaignState
	}{{"deadline", false, domain.StateBudgetExhausted}, {"cancel", true, domain.StateCancelled}} {
		t.Run(tc.name, func(t *testing.T) {
			e := bareEngine(t)
			r := testRun(t, e, importWarehouse(t, e))
			id := "cand-1"
			r.res.Verdict, r.res.SelectedCandidate = domain.VerdictTestedPass, &id
			r.res.Gate = policy.GateDecision{Passed: true, ExitCode: 0, Mode: "strict", Outcome: "TESTED_PASS"}
			if err := r.storeResult(context.Background(), domain.StateCompleted); err != nil {
				t.Fatal(err)
			}
			err := error(context.DeadlineExceeded)
			if tc.cancel {
				if _, err := e.mutate(context.Background(), testProject, r.c.ID, func(x *Campaign) error { x.CancelRequested = true; return nil }); err != nil {
					t.Fatal(err)
				}
				err = context.Canceled
			}
			e.afterRun(context.Background(), context.Background(), r, err)
			c := get(t, e, r.c.ID)
			res, rerr := e.Result(context.Background(), c)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if c.State != tc.state || res.Verdict != domain.VerdictInconclusive || res.Gate.Passed || res.Gate.ExitCode == policy.ExitOK || res.SelectedCandidate != nil {
				t.Fatalf("state %s verdict %s gate %+v", c.State, res.Verdict, res.Gate)
			}
		})
	}
}

// RL-FR-21, RL-T-09: a step-execution failure (e.g. a SQL/driver error) is not an oracle detection.
func TestNegativeControlNeedsInvariantFailure(t *testing.T) {
	stepOnly := &rehearsal.Trace{Failure: "migration m1 failed: connection reset"}
	if stepOnly.Status() != oracle.Fail {
		t.Fatal("precondition: Failure-only trace reports FAIL")
	}
	if oracleDetected(stepOnly) {
		t.Fatal("step failure counted as oracle detection")
	}
	detected := &rehearsal.Trace{Checkpoints: []rehearsal.Checkpoint{{AfterSteps: 1, Results: []oracle.Result{{Invariant: "no-lost-orders", Status: oracle.Fail}}}}}
	if !oracleDetected(detected) {
		t.Fatal("invariant failure not counted as detection")
	}
	infra := &rehearsal.Trace{InfraError: "docker down", Checkpoints: detected.Checkpoints}
	if oracleDetected(infra) {
		t.Fatal("infra error counted as detection")
	}
}

// RL-FR-22, §8.4: the release spec alone cannot switch on forward-only; it needs the policy AND a
// recorded digest-bound approval.
func TestForwardOnlyNeedsPolicyAndApproval(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	r.spec.Recovery = &releases.RecoverySpec{AllowForwardOnly: true}
	if r.forwardOnly(ctx) {
		t.Fatal("release spec flag alone enabled forward-only")
	}
	r.pol.Recovery.AllowForwardOnly = true
	if r.forwardOnly(ctx) {
		t.Fatal("forward-only enabled without a recorded approval")
	}
	if err := e.Approve(ctx, testProject, ForwardOnlyResource, r.rel.Resolved.SpecDigest, "reviewer", "accept forward-only"); err != nil {
		t.Fatal(err)
	}
	if !r.forwardOnly(ctx) {
		t.Fatal("approved forward-only under a permitting policy not honoured")
	}
	r.pol = policy.Builtin()
	if r.forwardOnly(ctx) {
		t.Fatal("approval honoured although the policy forbids forward-only")
	}
}

// RL-FR-22: decide() with a lab-passed candidate and UNKNOWN recovery never gates as pass, even when the
// release spec requests forward-only.
func TestDecideUnknownRecoveryBlocks(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	r.spec.Recovery = &releases.RecoverySpec{AllowForwardOnly: true}
	r.res.NegativeControl = "DETECTED:cx1"
	r.res.Candidates = []CandidateResult{{ID: "c1", Origin: "model", LabVerdict: "LAB_PASS", ModelVerdict: "MODEL_PASS", Coverage: "MODEL_CHECKED",
		Recovery: []rehearsal.Recovery{{AfterSteps: 1, Verdict: domain.RecoveryUnknown}}}}
	r.plan.Candidates = []compiler.PlannedCandidate{{ID: "c1", Coverage: "MODEL_CHECKED"}}
	r.decide(true, r.forwardOnly(context.Background()))
	if r.res.Gate.Passed || r.res.Gate.ExitCode == policy.ExitOK {
		t.Fatalf("UNKNOWN recovery passed: %+v", r.res.Gate)
	}
}

// RL-FR-17, RL-T-09: candidates the planner marks MODEL_UNKNOWN are not reported as MODEL_PASS, and a
// model-only campaign whose only candidates are unknown-tainted is INCONCLUSIVE, not MODEL_ONLY.
func TestModelUnknownCandidates(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	r.plan.Verdict = "INCONCLUSIVE"
	r.plan.Candidates = []compiler.PlannedCandidate{{ID: "u1", Coverage: "MODEL_UNKNOWN", Actions: []string{"a"}}}
	r.res = r.newResult()
	if r.res.Candidates[0].ModelVerdict != "MODEL_UNKNOWN" {
		t.Fatalf("model verdict %s", r.res.Candidates[0].ModelVerdict)
	}
	r.decide(false, false)
	if r.res.Verdict != domain.VerdictInconclusive || r.res.Gate.Passed {
		t.Fatalf("verdict %s", r.res.Verdict)
	}
}

// ---------- state machine ----------

// RL-NFR-10: a worker that lost its lease is fenced: its stage writes fail and it never fails the
// campaign another worker reclaimed.
func TestLeaseLostIsFenced(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	// Worker B reclaimed the campaign as attempt 2.
	if _, err := e.mutate(ctx, testProject, r.c.ID, func(x *Campaign) error {
		x.Attempt, x.State = 2, domain.StateModeling
		x.Lease = &Lease{Worker: "worker-b", Until: domain.Now().Add(time.Minute)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.stage(ctx, domain.StateProvisioning, "x"); !errors.Is(err, errLeaseLost) {
		t.Fatalf("stage write not fenced: %v", err)
	}
	e.afterRun(ctx, ctx, r, context.Canceled)
	e.afterRun(ctx, ctx, r, errors.New("boom"))
	c := get(t, e, r.c.ID)
	if c.State != domain.StateModeling || c.Lease == nil || c.Lease.Worker != "worker-b" {
		t.Fatalf("lost-lease worker changed the campaign: %s %+v", c.State, c.Lease)
	}
}

// RL-NFR-10: worker shutdown (parent context cancelled, no cancel request) leaves the campaign for
// lease-expiry requeue instead of failing it.
func TestShutdownLeavesCampaignForRequeue(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	e.afterRun(parent, parent, r, context.Canceled)
	c := get(t, e, r.c.ID)
	if c.State.Terminal() {
		t.Fatalf("shutdown made the campaign terminal: %s %s", c.State, c.Verdict)
	}
	if c.Lease != nil && c.Lease.Until.After(domain.Now()) {
		t.Fatal("lease not released on shutdown")
	}
}

// RL-NFR-09: Retry is idempotent per original campaign and keeps the replay spec.
func TestRetryIdempotentKeepsReplay(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	ctx := context.Background()
	sp := &ReplaySpec{Bundle: "bdl_x", Verdict: "MODEL_ONLY", IRDigest: "sha256:" + strings.Repeat("b", 64), KeyID: bundle.KeyID(e.Signer.Pub)}
	orig := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateFailed, Verdict: domain.VerdictInfraError, Mode: "model", Replay: sp})
	a, err := e.Retry(ctx, testProject, orig.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Retry(ctx, testProject, orig.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID {
		t.Fatalf("retry created two campaigns: %s %s", a.ID, b.ID)
	}
	if a.Replay == nil || a.Replay.Bundle != "bdl_x" || a.Attempt != 2 {
		t.Fatalf("retry lost replay spec or attempt: %+v attempt %d", a.Replay, a.Attempt)
	}
}

// RL-NFR-10: a campaign stuck in VALIDATING (crash mid-revalidate) is recovered by the reaper and on an
// idempotent re-POST.
func TestStaleValidatingRecovered(t *testing.T) {
	e := bareEngine(t)
	e.LeaseTTL = 20 * time.Millisecond
	rel := importWarehouse(t, e)
	ctx := context.Background()
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateValidating, Mode: "model", IdempotencyKey: "k-stuck"})
	time.Sleep(50 * time.Millisecond)
	got, created, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model", IdempotencyKey: "k-stuck"}, "dev")
	if err != nil || created || got.ID != c.ID {
		t.Fatalf("idempotent hit: %v %v", err, created)
	}
	if got.State != domain.StateWaitingApproval {
		t.Fatalf("stuck VALIDATING not revalidated on idempotent hit: %s", got.State)
	}
	d := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateDraft, Mode: "model"})
	time.Sleep(50 * time.Millisecond)
	if _, err := e.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if s := get(t, e, d.ID).State; s != domain.StateWaitingApproval {
		t.Fatalf("stale DRAFT not reaped: %s", s)
	}
}

// RL-NFR-10: an approval stored while revalidate was already computing pending approvals is not lost.
func TestApprovalDuringRevalidateNotLost(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	ctx := context.Background()
	c, _, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model"}, "dev")
	if err != nil || c.State != domain.StateWaitingApproval || len(c.PendingApproval) < 2 {
		t.Fatalf("setup: %v %s %d", err, c.State, len(c.PendingApproval))
	}
	pending := c.PendingApproval
	for _, a := range pending[:len(pending)-1] {
		if err := e.Approve(ctx, testProject, a.Resource, a.Digest, "r1", ""); err != nil {
			t.Fatal(err)
		}
	}
	last := pending[len(pending)-1]
	fired := false
	e.testHookAfterPending = func() {
		if fired {
			return
		}
		fired = true
		// A concurrent reviewer stores the last approval; its own revalidate sees VALIDATING and returns.
		rec, _ := storage.NewRecord(storage.KindApproval, testProject, domain.NewID("apr"), Approval{Resource: last.Resource, Digest: last.Digest, By: "r2", At: domain.Now()})
		rec.Key = approvalKey(last.Resource, last.Digest)
		if err := e.Store.Put(ctx, rec); err != nil {
			t.Error(err)
		}
	}
	if _, err := e.Revalidate(ctx, testProject, c.ID); err != nil {
		t.Fatal(err)
	}
	if s := get(t, e, c.ID).State; s != domain.StateQueued {
		t.Fatalf("approval lost, campaign stuck in %s", s)
	}
}

// RL-NFR-10: a poison campaign that keeps losing its lease is failed after MaxAttempts, not requeued forever.
func TestLeaseRequeueAttemptCap(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StatePlanning, Mode: "model", Attempt: MaxAttempts, Crashes: MaxAttempts - 1,
		Lease: &Lease{Worker: "dead", Until: domain.Now().Add(-time.Minute)}})
	got, err := e.claim(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("poison campaign re-claimed (attempt %d)", got.Attempt)
	}
	x := get(t, e, c.ID)
	if x.State != domain.StateFailed || x.Verdict != domain.VerdictInfraError {
		t.Fatalf("state %s verdict %s", x.State, x.Verdict)
	}
}

// RL-NFR-10: a panic inside the pipeline fails the campaign instead of crashing the worker.
func TestPipelinePanicRecovered(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	err := r.guarded(func() error { panic("boom") })
	if err == nil || domain.CodeOf(err) != domain.CodeInternal {
		t.Fatalf("panic not converted: %v", err)
	}
}

// RL-NFR-01: per-project maxConcurrentCampaigns is enforced when claiming queued work.
func TestConcurrentCampaignCap(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	live := &Lease{Worker: "other", Until: domain.Now().Add(time.Minute)}
	putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateRehearsing, Mode: "model", Lease: live, ConcurrencyLimit: 1})
	q := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model", ConcurrencyLimit: 1})
	got, err := e.claim(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("claimed %s beyond the per-project cap", got.ID)
	}
	if _, err := e.mutate(context.Background(), testProject, q.ID, func(x *Campaign) error { x.ConcurrencyLimit = 2; return nil }); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.claim(context.Background(), nil); got == nil || got.ID != q.ID {
		t.Fatal("queued campaign not claimed under the cap")
	}
}

// RL-NFR-10: RunToCompletion only claims the campaign it was asked to drive.
func TestClaimOnlyTarget(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	other := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	target := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	got, err := e.claim(context.Background(), &target.ID)
	if err != nil || got == nil || got.ID != target.ID {
		t.Fatalf("claimed %+v err %v", got, err)
	}
	if get(t, e, other.ID).Lease != nil {
		t.Fatal("unrelated campaign leased")
	}
}

// RL-FR-16: a full campaign whose runtime profile has no lab implementation is UNSUPPORTED.
func TestUnimplementedRuntimeRejected(t *testing.T) {
	e := bareEngine(t)
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "release.yaml")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "runtime: compose-pg", "runtime: kind-pg", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	rel, err := e.ImportRelease(context.Background(), testProject, dir, "release.yaml", "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := e.Start(context.Background(), testProject, rel.ID, Options{}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if c.State != domain.StatePolicyDenied || c.Verdict != domain.VerdictUnsupported {
		t.Fatalf("state %s verdict %s", c.State, c.Verdict)
	}
}

// ---------- packaging and replay ----------

// RL-FR-26: when no bundle can be produced the persisted result says so.
func TestBundleNotProducedNotePersisted(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	e.Signer = nil
	if err := r.storeAndPackage(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err := e.Result(context.Background(), get(t, e, r.c.ID))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range res.Coverage.Untested {
		found = found || strings.HasPrefix(u, "bundle not produced")
	}
	if !found {
		t.Fatalf("note missing: %v", res.Coverage.Untested)
	}
}

// RL-NFR-09: packaging twice for the same campaign (lease-expiry retry) yields one bundle.
func TestPackagingIdempotent(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	if err := r.packageBundle(ctx); err != nil {
		t.Fatal(err)
	}
	first := r.c.BundleID
	if err := r.packageBundle(ctx); err != nil {
		t.Fatal(err)
	}
	if r.c.BundleID != first {
		t.Fatalf("second bundle %s for the same campaign (first %s)", r.c.BundleID, first)
	}
	recs, _, _ := e.Store.List(ctx, storage.KindBundle, testProject, storage.ListQuery{Parent: r.c.ID, Limit: 10})
	if len(recs) != 1 {
		t.Fatalf("%d bundle records", len(recs))
	}
}

// packagedBundle returns the bytes of a bundle produced by this engine for the warehouse release.
func packagedBundle(t *testing.T, e *Engine, mutate func(r *run)) []byte {
	t.Helper()
	r := testRun(t, e, importWarehouse(t, e))
	if mutate != nil {
		mutate(r)
	}
	if err := r.packageBundle(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, b, err := e.Bundle(context.Background(), testProject, r.c.BundleID)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func releaseCount(t *testing.T, e *Engine) int {
	t.Helper()
	recs, _, err := e.Store.List(context.Background(), storage.KindRelease, testProject, storage.ListQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return len(recs)
}

// RL-NFR-14, SD-11: an untrusted bundle is refused before anything is imported as a release.
func TestReplayUntrustedImportsNothing(t *testing.T) {
	e := bareEngine(t)
	b := packagedBundle(t, e, nil)
	before := releaseCount(t, e)
	_, _, _, err := e.ImportBundleForReplay(context.Background(), testProject, b, nil, "dev")
	if domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("untrusted bundle: %v", err)
	}
	if releaseCount(t, e) != before {
		t.Fatal("untrusted bundle created a release")
	}
}

// RL-T-02, RL-T-24: replay rejects inputs that do not re-resolve to the digests in the signed manifest.
func TestReplayDigestMismatchRejected(t *testing.T) {
	e := bareEngine(t)
	b := packagedBundle(t, e, func(r *run) {
		res := *r.rel.Resolved
		res.SpecDigest = "sha256:" + strings.Repeat("0", 64)
		rel := *r.rel
		rel.Resolved = &res
		r.rel = &rel
	})
	before := releaseCount(t, e)
	_, _, _, err := e.ImportBundleForReplay(context.Background(), testProject, b, []string{bundle.KeyID(e.Signer.Pub)}, "dev")
	if err == nil {
		t.Fatal("bundle whose inputs do not reproduce its signed spec digest was accepted")
	}
	if releaseCount(t, e) != before {
		t.Fatal("mismatching bundle created a release")
	}
}

// RL-FR-27, RL-T-24: a valid trusted replay imports a release whose Source is a stable bundle marker.
func TestReplayTrustedImport(t *testing.T) {
	e := bareEngine(t)
	b := packagedBundle(t, e, nil)
	rel, sp, rep, err := e.ImportBundleForReplay(context.Background(), testProject, b, []string{bundle.KeyID(e.Signer.Pub)}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Source != ReplaySourcePrefix+rep.Manifest.BundleID || !rel.IsReplay() {
		t.Fatalf("source %q", rel.Source)
	}
	if strings.ContainsAny(rel.Source, `/\`) {
		t.Fatalf("replay source looks like a path: %q", rel.Source)
	}
	if sp.ReleaseSpecDigest != rel.Resolved.SpecDigest {
		t.Fatalf("replay spec digest %q", sp.ReleaseSpecDigest)
	}
}

// RL-T-24: a bundle whose plan.yaml does not parse is refused for replay.
func TestReplayInvalidPlanRejected(t *testing.T) {
	e := bareEngine(t)
	b := packagedBundle(t, e, nil)
	rep := bundle.Inspect(b, nil, domain.Now())
	files := map[string][]byte{}
	for n, d := range rep.Files {
		if n != "manifest.json" && n != "signature.json" {
			files[n] = d
		}
	}
	files["plan.yaml"] = []byte("steps: [unterminated")
	m := *rep.Manifest
	m.BundleID, m.Files, m.CreatedAt = "", nil, ""
	nb, _, err := bundle.Build(m, files, e.Signer)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.ImportBundleForReplay(context.Background(), testProject, nb, []string{bundle.KeyID(e.Signer.Pub)}, "dev"); err == nil {
		t.Fatal("invalid plan.yaml accepted")
	}
}

// RL-T-24: an empty bundle plan only matches a replay that also selected no actions.
func TestReplayEmptyPlanMatch(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	r.c.Replay = &ReplaySpec{Verdict: string(r.res.Verdict), IRDigest: r.plan.IRDigest}
	r.res.Candidates = []CandidateResult{{ID: "m1", Origin: "model", Actions: []string{"deploy"}, ModelVerdict: "MODEL_PASS", LabVerdict: "NOT_RUN"}}
	if rep := r.compareReplay(); rep.PlanMatch || rep.Matches {
		t.Fatalf("empty bundle plan matched a replay with actions: %+v", rep)
	}
}

// RL-FR-26: input files with names outside the bundle's path alphabet still travel in the bundle and
// come back on replay extraction.
func TestBundleEncodesUnusualInputPaths(t *testing.T) {
	e := bareEngine(t)
	odd := "services/api/src/@types/my notes+x.ts"
	b := packagedBundle(t, e, func(r *run) {
		d, err := storage.PutBytes(context.Background(), e.CAS, []byte("export {}"))
		if err != nil {
			t.Fatal(err)
		}
		snap := map[string]string{}
		for k, v := range r.rel.Snapshot {
			snap[k] = v
		}
		snap[odd] = d
		rel := *r.rel
		rel.Snapshot = snap
		r.rel = &rel
	})
	rep := bundle.Inspect(b, []string{bundle.KeyID(e.Signer.Pub)}, domain.Now())
	if !rep.Valid {
		t.Fatalf("bundle invalid: %v", rep.Problems)
	}
	dir := t.TempDir()
	if err := extractInputs(rep, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(odd)))
	if err != nil || string(got) != "export {}" {
		t.Fatalf("unusual path not restored: %v", err)
	}
}
