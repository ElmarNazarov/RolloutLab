package campaign

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// RL-NFR-09, RL-NFR-10: a repeated Retry after the retried campaign was requeued (attempt 3, running
// under another worker's fence) must not rewrite its attempt counter: that would fence out the running
// worker and lower the poison count. The attempt and the link to the original are written at creation.
func TestRetryDoesNotRewriteAttempt(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	ctx := context.Background()
	orig := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateFailed, Verdict: domain.VerdictInfraError, Mode: "model", Attempt: 1})
	a, err := e.Retry(ctx, testProject, orig.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if a.Attempt != 2 || a.RetryOf != orig.ID {
		t.Fatalf("retry attempt %d retryOf %q", a.Attempt, a.RetryOf)
	}
	// The retried campaign was claimed and requeued once by another worker.
	if _, err := e.mutate(ctx, testProject, a.ID, func(x *Campaign) error {
		x.State, x.Attempt = domain.StateModeling, 3
		x.Lease = &Lease{Worker: "worker-b", Until: domain.Now().Add(time.Minute)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b, err := e.Retry(ctx, testProject, orig.ID, "dev")
	if err != nil || b.ID != a.ID {
		t.Fatalf("second retry: %v %v", err, b)
	}
	x := get(t, e, a.ID)
	if x.Attempt != 3 || x.Lease == nil || x.Lease.Worker != "worker-b" {
		t.Fatalf("repeated retry rewrote the running attempt: attempt %d lease %+v", x.Attempt, x.Lease)
	}
	// The running worker's fence is still valid.
	if err := (fence{worker: "worker-b", attempt: 3}).check(x); err != nil {
		t.Fatalf("running worker fenced out: %v", err)
	}
	// The creation record already carried the attempt: the first history entry is the campaign itself.
	if x.History == nil {
		t.Fatal("no history")
	}
}

// RL-FR-22, RL-T-09: an error after the result was stored as TESTED_PASS (e.g. a failing second store or a
// database error on finish) must not leave the passing gate on a FAILED campaign.
func TestFailureAfterPassStoredOverridesGate(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	id := "cand-1"
	r.res.Verdict, r.res.SelectedCandidate = domain.VerdictTestedPass, &id
	r.res.Gate = policy.GateDecision{Passed: true, ExitCode: 0, Mode: "strict", Outcome: "TESTED_PASS"}
	if err := r.storeResult(ctx, domain.StateCompleted); err != nil {
		t.Fatal(err)
	}
	e.afterRun(ctx, ctx, r, errors.New("database unavailable"))
	c := get(t, e, r.c.ID)
	if c.State != domain.StateFailed || c.Verdict != domain.VerdictInfraError {
		t.Fatalf("state %s verdict %s", c.State, c.Verdict)
	}
	if c.Summary != nil && (c.Summary.Gate.Passed || c.Summary.Gate.ExitCode == policy.ExitOK) {
		t.Fatalf("FAILED campaign keeps a passing summary gate: %+v", c.Summary.Gate)
	}
	if c.ResultDigest != "" {
		res, err := e.Result(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		if res.Gate.Passed || res.Gate.ExitCode == policy.ExitOK || res.SelectedCandidate != nil || res.Verdict == domain.VerdictTestedPass {
			t.Fatalf("FAILED campaign keeps a passing result: %s %+v", res.Verdict, res.Gate)
		}
	}
}

// RL-FR-26, RL-NFR-09: a bundle from an earlier attempt that records another verdict is unlinked from the
// campaign and revoked, so export never hands out a pass bundle for a non-pass campaign.
func TestConflictingBundleUnlinkedAndRevoked(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	r.res.Verdict = domain.VerdictTestedPass
	if err := r.packageBundle(ctx); err != nil {
		t.Fatal(err)
	}
	first := r.c.BundleID
	if first == "" {
		t.Fatal("no bundle")
	}
	// Attempt 2 decides INCONCLUSIVE.
	r.res.Verdict = domain.VerdictInconclusive
	r.res.Gate = r.pol.Decide(policy.GateInput{Verdict: r.res.Verdict, SignatureValid: true, ScopeMatches: true})
	if err := r.storeAndPackage(ctx); err != nil {
		t.Fatal(err)
	}
	c := get(t, e, r.c.ID)
	if c.BundleID != "" {
		t.Fatalf("campaign still links bundle %s with another verdict", c.BundleID)
	}
	if _, _, err := e.Bundle(ctx, testProject, first); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("revoked bundle still served: %v", err)
	}
}

// RL-FR-22, RL-FR-26: a cancel after packaging unlinks and revokes the bundle of the passing decision.
func TestCancelAfterPackagingRevokesBundle(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	id := "cand-1"
	r.res.Verdict, r.res.SelectedCandidate = domain.VerdictTestedPass, &id
	if err := r.storeAndPackage(ctx); err != nil {
		t.Fatal(err)
	}
	b := r.c.BundleID
	if b == "" {
		t.Fatal("no bundle")
	}
	if _, err := e.mutate(ctx, testProject, r.c.ID, func(x *Campaign) error { x.CancelRequested = true; return nil }); err != nil {
		t.Fatal(err)
	}
	e.afterRun(ctx, ctx, r, context.Canceled)
	c := get(t, e, r.c.ID)
	if c.State != domain.StateCancelled || c.BundleID != "" {
		t.Fatalf("state %s bundle %q", c.State, c.BundleID)
	}
	if _, _, err := e.Bundle(ctx, testProject, b); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("revoked bundle still served: %v", err)
	}
}

// RL-NFR-10: lease releases on graceful shutdown do not count toward the poison cap; only expiries do.
func TestShutdownReleaseNotCountedAsCrash(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	ctx := context.Background()
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StatePlanning, Mode: "model", Attempt: MaxAttempts + 2, Crashes: MaxAttempts - 1,
		Lease: &Lease{Worker: "w", Until: domain.Now().Add(-time.Second), Released: true}})
	got, err := e.claim(ctx, nil)
	if err != nil || got == nil || got.ID != c.ID {
		t.Fatalf("released campaign not requeued: %v %v", err, got)
	}
	if got.Crashes != MaxAttempts-1 || got.Attempt != MaxAttempts+3 {
		t.Fatalf("crashes %d attempt %d", got.Crashes, got.Attempt)
	}
	// An expired (not released) lease is a crash and counts.
	d := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StatePlanning, Mode: "model", Attempt: 5,
		Lease: &Lease{Worker: "dead", Until: domain.Now().Add(-time.Minute)}})
	got, err = e.claim(ctx, &d.ID)
	if err != nil || got == nil || got.Crashes != 1 || got.Attempt != 6 {
		t.Fatalf("crash requeue: %v %+v", err, got)
	}
}

// RL-NFR-10: the shutdown branch marks the lease as released.
func TestShutdownMarksLeaseReleased(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	e.afterRun(parent, parent, r, context.Canceled)
	c := get(t, e, r.c.ID)
	if c.Lease == nil || !c.Lease.Released {
		t.Fatalf("lease not marked released: %+v", c.Lease)
	}
}

// RL-NFR-10: a fenced finish that reaches a terminal record is refused before the terminal shortcut and
// emits no finished event or outbox row.
func TestFinishFencedOnTerminalNoEvent(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	ctx := context.Background()
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateCompleted, Verdict: domain.VerdictModelOnly, Mode: "model"})
	before := get(t, e, c.ID).UpdatedAt
	if _, err := e.finishF(ctx, c, domain.StateFailed, domain.VerdictInfraError, nil, fence{worker: e.Worker, attempt: 1}); !errors.Is(err, errLeaseLost) {
		t.Fatalf("fenced finish on terminal record: %v", err)
	}
	if _, err := e.finish(ctx, c, domain.StateFailed, domain.VerdictInfraError, nil); err != nil {
		t.Fatal(err)
	}
	x := get(t, e, c.ID)
	if x.State != domain.StateCompleted || !x.UpdatedAt.Equal(before) {
		t.Fatalf("terminal record rewritten: %s %v %v", x.State, x.UpdatedAt, before)
	}
	evs, err := e.Store.Events(ctx, testProject, c.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Type == "finished" {
			t.Fatal("finished event emitted for a no-op finish")
		}
	}
	recs, _, _ := e.Store.List(ctx, storage.KindOutbox, testProject, storage.ListQuery{Limit: 10})
	if len(recs) != 0 {
		t.Fatalf("%d outbox rows for a no-op finish", len(recs))
	}
}

// RL-NFR-10: the heartbeat does not extend a lease that now belongs to another attempt of this worker.
func TestHeartbeatChecksAttempt(t *testing.T) {
	e := bareEngine(t)
	e.LeaseTTL = 30 * time.Millisecond
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateModeling, Mode: "model", Attempt: 2,
		Lease: &Lease{Worker: e.Worker, Until: domain.Now().Add(time.Minute)}})
	stale := *c
	stale.Attempt = 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { e.heartbeat(ctx, &stale, cancel); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat of a stale attempt kept running")
	}
	if ctx.Err() == nil {
		t.Fatal("stale attempt not cancelled")
	}
}

// RL-FR-16: a full campaign already queued (or requeued) with a runtime profile that
// has no lab implementation is UNSUPPORTED when the worker picks it up, not run.
func TestPipelineRechecksLabRuntime(t *testing.T) {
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
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "full"})
	if found, err := e.runOnce(context.Background(), &c.ID); err != nil || !found {
		t.Fatalf("run: %v %v", found, err)
	}
	x := get(t, e, c.ID)
	if x.State != domain.StatePolicyDenied || x.Verdict != domain.VerdictUnsupported {
		t.Fatalf("state %s verdict %s", x.State, x.Verdict)
	}
}
