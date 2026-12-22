package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/metrics"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// run is the per-execution context shared by stages.
type run struct {
	e        *Engine
	c        *Campaign
	rel      *Release
	reg      *releases.Registry
	dir      string
	spec     releases.ReleaseSpec
	pol      policy.Policy
	inv      *inventory.Inventory
	ir       *compiler.IR
	gaps     []compiler.ModelGap
	plan     *compiler.PlanResult
	env      *rehearsal.Env
	res      *Result
	started  time.Time
	excluded []rehearsal.Excluded
	notes    []string
	// labNotes collects the UNKNOWN notes labs report while running (lab.Lab.Notes).
	labNotes labNotes
	fence    fence
	cxStored bool
	// labRuntime names the lab runtime implementation that executed rehearsals ("" when none ran).
	labRuntime string
}

func (e *Engine) execute(parent context.Context, c *Campaign) {
	r := &run{e: e, c: c, started: domain.Now(), fence: fence{worker: e.Worker, attempt: c.Attempt}}
	defer func() {
		if r.dir != "" {
			_ = os.RemoveAll(r.dir)
		}
	}()
	wall := time.Duration(max(c.Budget.MaxWallSeconds, 60)) * time.Second
	ctx, cancel := context.WithTimeout(parent, wall)
	defer cancel()
	err := r.guarded(func() error { return r.pipeline(ctx) })
	e.afterRun(parent, ctx, r, err)
}

// guarded runs fn and turns a panic into an internal error so the campaign fails instead of the worker
// process crashing (and re-claiming the same poison campaign after restart).
func (r *run) guarded(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = domain.E(domain.CodeInternal, "internal error during campaign execution: %v", p)
		}
	}()
	return fn()
}

// afterRun settles a pipeline that returned an error. parent is the worker context; ctx carries the
// wall-clock budget.
func (e *Engine) afterRun(parent, ctx context.Context, r *run, err error) {
	if err == nil {
		return
	}
	bg := context.WithoutCancel(ctx)
	cur, _, gerr := e.Get(bg, r.c.Project, r.c.ID)
	if gerr != nil || cur.State.Terminal() {
		return
	}
	if errors.Is(err, errLeaseLost) || r.fence.check(cur) != nil {
		// Another worker (or attempt) owns the campaign now: leave it alone.
		return
	}
	switch {
	case cur.CancelRequested || errors.Is(err, errCancelled):
		r.override(bg, domain.StateCancelled, "campaign cancelled before completion; nothing after the cancel is evidence")
		if cur.State != domain.StateCancelling {
			cur, _ = e.setStateF(bg, cur, domain.StateCancelling, "cancelled", r.fence)
		}
		if cur != nil {
			_, _ = e.finishF(bg, cur, domain.StateCancelled, domain.VerdictInconclusive, nil, r.fence)
		}
	case parent.Err() != nil:
		// Worker shutdown (e.g. Ctrl-C): not a campaign failure. Release the lease so another worker
		// requeues the campaign promptly as a new attempt.
		// The lease is marked released so the requeue does not count as a crash toward MaxAttempts.
		if _, err := e.mutateF(bg, cur.Project, cur.ID, r.fence, func(x *Campaign) error {
			x.Lease.Until, x.Lease.Released = domain.Now().Add(-time.Second), true
			return nil
		}); err == nil {
			e.releaseOwnSlot(bg, cur.Project, cur.ID, slotHolder{Worker: e.Worker, Attempt: cur.Attempt})
		}
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		e.Metrics.BudgetExhausted(cur.Project, metrics.ResourceWallClock)
		r.override(bg, domain.StateBudgetExhausted, "wall-clock budget exhausted before the campaign completed")
		_, _ = e.finishF(bg, cur, domain.StateBudgetExhausted, domain.VerdictInconclusive, &ErrorInfo{Code: domain.CodeResourceLimit, Message: "wall-clock budget exhausted; best result so far recorded"}, r.fence)
	default:
		// A failure after the result was stored (e.g. the second store, a bundle panic or a database error
		// on finish) must not leave a stored passing gate on a FAILED campaign (RL-FR-22).
		r.override(bg, domain.StateFailed, "campaign failed before completion: "+err.Error())
		_, _ = e.failF(bg, cur, err, r.fence)
	}
}

// override records an interrupted campaign's result as INCONCLUSIVE with a recomputed, blocking gate and
// no selected candidate, whatever the pipeline had decided before the interruption.
func (r *run) override(ctx context.Context, state domain.CampaignState, note string) {
	if r.res == nil {
		// This attempt has no result of its own. Whatever result, summary or bundle link the record still
		// carries is an earlier attempt's and is not evidence for this ending (RL-FR-22): drop it.
		if c, err := r.e.mutateF(ctx, r.c.Project, r.c.ID, r.fence, func(x *Campaign) error {
			dropStaleResult(x)
			return nil
		}); err == nil {
			r.c = c
		}
		return
	}
	r.res.Verdict = domain.VerdictInconclusive
	r.res.SelectedCandidate = nil
	r.res.Gate = r.pol.Decide(policy.GateInput{Verdict: domain.VerdictInconclusive, SignatureValid: true, ScopeMatches: true})
	r.res.Coverage.Untested = append(r.res.Coverage.Untested, note)
	if cur, _, err := r.e.Get(ctx, r.c.Project, r.c.ID); err == nil && cur.BundleID != "" {
		// The bundle records the pre-interruption verdict: unlink and revoke it so no consumer exports it
		// for this campaign (RL-FR-26).
		r.res.Coverage.Untested = append(r.res.Coverage.Untested, "bundle "+cur.BundleID+" was packaged before the interruption and has been revoked; this campaign's verdict is INCONCLUSIVE")
		r.unlinkBundle(ctx, cur.BundleID, "campaign "+r.c.ID+" was interrupted after packaging; its verdict is INCONCLUSIVE")
	}
	if err := r.storeResult(ctx, state); err != nil {
		// Fail closed: without a stored override, drop the reference to the earlier (possibly passing) result.
		if c, merr := r.e.mutateF(ctx, r.c.Project, r.c.ID, r.fence, func(x *Campaign) error {
			x.ResultDigest, x.Summary = "", nil
			return nil
		}); merr == nil {
			r.c = c
		}
	}
}

func (r *run) stage(ctx context.Context, to domain.CampaignState, reason string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c, err := r.e.setStateF(ctx, r.c, to, reason, r.fence)
	if err != nil {
		return err
	}
	r.c = c
	return nil
}

func (r *run) pipeline(ctx context.Context) error {
	e := r.e
	var err error
	if e.testHookPipelineStart != nil {
		if err := e.testHookPipelineStart(); err != nil {
			return err
		}
	}
	if r.rel, err = e.GetRelease(ctx, r.c.Project, r.c.Release); err != nil {
		return err
	}
	if r.reg, r.dir, err = e.materialize(ctx, r.rel); err != nil {
		return err
	}
	r.spec = r.rel.Resolved.Spec
	r.pol = e.policyFor(ctx, r.c.Project, r.reg, r.spec.PolicyRef, r.rel.Resolved.Inputs.Policy)
	if r.c.Mode != "model" && !slices.Contains(LabRuntimes, r.spec.Runtime) {
		// Re-checked here for campaigns queued or requeued before revalidate enforced it: evidence must never
		// claim a runtime profile the lab does not implement (RL-FR-16).
		_, err := e.finishF(ctx, r.c, domain.StatePolicyDenied, domain.VerdictUnsupported, &ErrorInfo{Code: domain.CodeUnsupported,
			Message: fmt.Sprintf("runtime profile %s has no lab implementation (implemented: %v)", r.spec.Runtime, LabRuntimes)}, r.fence)
		return err
	}

	// MODELING: inventory and IR.
	if err := r.stage(ctx, domain.StateModeling, "build inventory and transition IR"); err != nil {
		return err
	}
	if r.inv, err = inventory.Build(r.reg, r.spec, inventory.Options{ApprovedContracts: r.approvedContracts(ctx)}); err != nil {
		return err
	}
	if err := r.putRecord(ctx, storage.KindInventory, r.inv); err != nil {
		return err
	}
	if r.ir, r.gaps, err = compiler.Build(r.spec, r.inv, r.c.Budget); err != nil {
		return err
	}
	e.event(ctx, r.c, "modeled", map[string]any{"services": len(r.ir.Model.Services), "migrations": len(r.ir.Model.Migrations), "unknowns": len(r.ir.Model.Unknowns)})

	// PLANNING
	if err := r.stage(ctx, domain.StatePlanning, "search the bounded state space"); err != nil {
		return err
	}
	plan, raw, err := e.Planner.Plan(ctx, r.ir, true)
	if err != nil {
		return err
	}
	r.plan = plan
	pd, err := storage.PutBytes(ctx, e.CAS, raw)
	if err != nil {
		return err
	}
	// A failed mutateF returns a nil campaign: keep r.c, afterRun settles the campaign through it.
	c, err := e.mutateF(ctx, r.c.Project, r.c.ID, r.fence, func(x *Campaign) error { x.PlanDigest = pd; x.GraphDigest = pd; return nil })
	if err != nil {
		return err
	}
	r.c = c
	e.event(ctx, r.c, "planned", map[string]any{"verdict": plan.Verdict, "states": plan.Stats.StatesExplored, "candidates": len(plan.Candidates), "counterexamples": len(plan.Counterexamples)})
	r.res = r.newResult()

	labOK := r.c.Mode == "full"
	var rt lab.Runtime
	if labOK && e.Runtime != nil {
		if rt, err = e.Runtime(); err != nil {
			r.res.Coverage.Untested = append(r.res.Coverage.Untested, "lab runtime unavailable: "+err.Error())
			labOK = false
		} else {
			r.labRuntime = rt.Name()
			r.res.LabRuntime = r.labRuntime
			// maxParallelLabs caps the open labs of the whole project, across campaigns (RL-NFR-01).
			rt = e.projectLabs(rt, r.c, r.pol.ProjectParallelLabs())
			rt = &notedLabs{Runtime: rt, notes: &r.labNotes}
		}
	} else if labOK {
		labOK = false
		r.res.Coverage.Untested = append(r.res.Coverage.Untested, "no lab runtime configured")
	}
	if labOK && len(plan.Candidates)+len(r.spec.Candidates) > 0 {
		if r.env, r.excluded, r.notes, err = rehearsal.NewEnv(rehearsal.EnvInput{Registry: r.reg, Spec: r.spec, Inventory: r.inv, Runtime: rt,
			Images: r.rel.Images, Approved: r.approvedInvariants(ctx), LeaseSeconds: max(r.c.Budget.MaxWallSeconds, 600)}); err != nil {
			return err
		}
		r.env.Emit = func(ev rehearsal.Event) { e.event(context.WithoutCancel(ctx), r.c, "lab", ev) }
		for _, x := range r.excluded {
			r.res.Coverage.Excluded = append(r.res.Coverage.Excluded, releases.MissingInput{Kind: "invariant", Ref: x.Ref, Need: x.Reason})
		}
		// UNKNOWN notes (components missing from the lab) are listed as UNKNOWN coverage gaps by decide().
		for _, n := range r.notes {
			if !strings.HasPrefix(n, lab.UnknownNotePrefix) {
				r.res.Coverage.Untested = append(r.res.Coverage.Untested, n)
			}
		}
		if len(r.env.Invariants) == 0 {
			r.res.Coverage.Untested = append(r.res.Coverage.Untested, "no approved invariants: lab runs cannot pass")
		}
		if err := r.rehearse(ctx); err != nil {
			return err
		}
	}

	// VERIFYING
	if err := r.stage(ctx, domain.StateVerifying, "derive verdict and gate"); err != nil {
		return err
	}
	r.decide(labOK, r.forwardOnly(ctx))
	if r.c.Replay != nil {
		r.res.Replay = r.compareReplay()
	}
	// PACKAGING
	if err := r.stage(ctx, domain.StatePackaging, "store result and bundle"); err != nil {
		return err
	}
	// The verdict is decided: bookkeeping is not interrupted by the wall clock any more. Cancellation
	// still wins (finish from CANCELLING fails and afterRun overrides the stored result).
	post := context.WithoutCancel(ctx)
	if err := r.storeAndPackage(post); err != nil {
		return err
	}
	_, err = e.finishF(post, r.c, domain.StateCompleted, r.res.Verdict, nil, r.fence)
	return err
}

// storeAndPackage persists the result, packages the bundle and, when no bundle could be produced,
// persists the result again so it discloses that.
func (r *run) storeAndPackage(ctx context.Context) error {
	if err := r.storeResult(ctx, domain.StateCompleted); err != nil {
		return err
	}
	if err := r.packageBundle(ctx); err != nil {
		if errors.Is(err, errLeaseLost) {
			return err
		}
		r.res.Coverage.Untested = append(r.res.Coverage.Untested, "bundle not produced: "+err.Error())
		return r.storeResult(ctx, domain.StateCompleted)
	}
	return nil
}

// forwardOnly reports whether forward-only risk is accepted for this campaign: the policy must permit it
// AND a human must have approved it for this release spec digest. The release spec's own
// recovery.allowForwardOnly is author input and never enables the exception by itself.
func (r *run) forwardOnly(ctx context.Context) bool {
	return r.pol.Recovery.AllowForwardOnly && r.rel != nil && r.rel.Resolved != nil &&
		r.e.ForwardOnlyApproved(ctx, r.c.Project, r.rel.Resolved.SpecDigest)
}

func (r *run) approvedContracts(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	for _, a := range r.rel.Resolved.Approvables {
		if a.Class == "contracts" && (!r.pol.RequiresApproval("contracts") || r.e.approved(ctx, r.c.Project, a)) {
			out[strings.TrimPrefix(a.Resource, "contract:")] = true
		}
	}
	return out
}

func (r *run) approvedInvariants(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	for _, a := range r.rel.Resolved.Approvables {
		if a.Class != "invariants" {
			continue
		}
		id := strings.TrimPrefix(a.Resource, "invariant:")
		if excludedInvariant(r.rel, id) && !r.e.approved(ctx, r.c.Project, a) {
			continue
		}
		if !r.pol.RequiresApproval("invariants") || r.e.approved(ctx, r.c.Project, a) {
			out[id] = true
		}
	}
	return out
}

func (r *run) putRecord(ctx context.Context, kind storage.Kind, doc any) error {
	rec, err := storage.NewRecord(kind, r.c.Project, domain.NewID(string(kind[:3])), doc)
	if err != nil {
		return err
	}
	rec.Parent = r.c.ID
	return r.e.Store.Put(ctx, rec)
}

func (r *run) newResult() *Result {
	p := r.plan
	res := &Result{ResultVersion: ResultVersion, CampaignID: r.c.ID, Project: r.c.Project, Release: r.c.Release, State: domain.StateVerifying,
		Verdict: domain.VerdictPending, Counterexamples: p.Counterexamples, CodeChangeRequired: p.CodeChangeRequired,
		Budget: r.c.Budget, Seed: r.spec.Seed, StartedAt: r.started, NegativeControl: "NOT_RUN",
		Digests: map[string]string{"releaseSpec": r.rel.Resolved.SpecDigest, "release": r.rel.Resolved.Digest, "ir": p.IRDigest, "plan": r.c.PlanDigest},
		Engine:  map[string]string{"planner": p.EngineVersion, "controlPlane": r.e.Version}}
	model := "MODEL_CHECKED"
	if p.Verdict == "INCONCLUSIVE" || p.Stats.Truncated {
		model = "MODEL_UNKNOWN"
	}
	res.Coverage = Coverage{Model: model, ProofScope: p.ProofScope, Gaps: p.CoverageGaps,
		Statement: "Evidence applies only to the listed versions, workload, fixture profile, invariants and lab runtime. It is not a production guarantee."}
	for _, g := range r.gaps {
		res.Coverage.ModelGaps = append(res.Coverage.ModelGaps, g.Subject+": "+g.Reason)
	}
	res.Coverage.Excluded = append(res.Coverage.Excluded, r.rel.Resolved.Excluded...)
	for _, cand := range p.Candidates {
		cand := cand
		mv := "MODEL_PASS"
		if cand.Coverage == "MODEL_UNKNOWN" {
			// Unknown-tainted path: the model did not establish safety.
			mv = "MODEL_UNKNOWN"
		}
		res.Candidates = append(res.Candidates, CandidateResult{ID: cand.ID, Origin: "model", Rank: cand.Rank, Actions: cand.Actions, Steps: cand.Steps,
			ModelVerdict: mv, LabVerdict: "NOT_RUN", Coverage: cand.Coverage, FirstIrreversibleIdx: cand.FirstIrreversibleIndex,
			ModelRecoveryBoundary: cand.ModelRecoveryBoundary, Score: &cand.Score})
	}
	for _, s := range p.Supplied {
		cr := CandidateResult{ID: s.ID, Origin: "supplied", ModelVerdict: s.Verdict, LabVerdict: "NOT_RUN", Counterexample: s.Counterexample}
		for _, sc := range r.spec.Candidates {
			if sc.ID == s.ID {
				cr.Actions = sc.Actions
			}
		}
		if s.Detail != "" {
			cr.Notes = append(cr.Notes, s.Detail)
		}
		res.Candidates = append(res.Candidates, cr)
	}
	return res
}

func (r *run) cand(id string) *CandidateResult {
	for i := range r.res.Candidates {
		if r.res.Candidates[i].ID == id {
			return &r.res.Candidates[i]
		}
	}
	return nil
}

func failOf(t *rehearsal.Trace) *Fail {
	cp, res, ok := t.FirstFailure()
	if !ok {
		if t.Failure != "" {
			return &Fail{AfterSteps: t.CompletedTo + 1, Invariant: "step-execution", Detail: t.Failure}
		}
		return nil
	}
	return &Fail{AfterSteps: cp.AfterSteps, Phase: cp.Phase, Invariant: res.Invariant, Detail: res.Detail}
}

// labRun executes one lab run and records its trace.
func (r *run) labRun(ctx context.Context, purpose, candID string, actions []string, opt rehearsal.RunOptions) (*rehearsal.Trace, Run, error) {
	if opt.LabID == "" {
		opt.LabID = fmt.Sprintf("%s-%s-%d", strings.TrimPrefix(r.c.ID, "cmp_")[:10], purpose[:3], time.Now().UnixMilli()%100000)
	}
	r.e.event(ctx, r.c, "run.start", map[string]any{"candidate": candID, "purpose": purpose, "lab": opt.LabID})
	t := r.env.Run(ctx, actions, opt)
	if ctx.Err() != nil {
		return t, Run{}, ctx.Err()
	}
	b, _ := json.Marshal(t)
	ref, err := storage.PutBytes(ctx, r.e.CAS, b)
	if err != nil {
		return t, Run{}, err
	}
	run := Run{Purpose: purpose, Lab: t.LabID, Status: string(t.Status()), Failure: t.Failure, Infra: t.InfraError, TraceRef: ref, Actions: len(t.Outcomes), FirstFail: failOf(t)}
	if t.InfraError != "" {
		run.Status = string(domain.VerdictInfraError)
	}
	_ = r.putRecord(ctx, storage.KindCandidateRun, map[string]any{"candidate": candID, "run": run})
	r.e.event(ctx, r.c, "run.done", map[string]any{"candidate": candID, "purpose": purpose, "status": run.Status, "firstFailure": run.FirstFail})
	return t, run, nil
}

// oracleDetected reports whether a lab oracle observed an invariant violation. A step-execution failure
// (SQL/driver error, lock timeout) or an infrastructure error is not a detection: it does not show that
// the oracle is sensitive to the violation (negative control, §8.5).
func oracleDetected(t *rehearsal.Trace) bool {
	if t == nil || t.InfraError != "" {
		return false
	}
	_, res, ok := t.FirstFailure()
	return ok && res.Status == oracle.Fail
}

func labVerdict(t *rehearsal.Trace) string {
	switch {
	case t.InfraError != "":
		return string(domain.VerdictInfraError)
	case t.Status() == oracle.Fail:
		return string(domain.VerdictObservedUnsafe)
	case t.Status() == oracle.Pass:
		return "LAB_PASS"
	}
	return string(domain.VerdictInconclusive)
}

func (r *run) rehearse(ctx context.Context) error {
	if err := r.stage(ctx, domain.StateProvisioning, "provision isolated labs"); err != nil {
		return err
	}
	if err := r.stage(ctx, domain.StateRehearsing, "rehearse candidates"); err != nil {
		return err
	}
	if r.c.Trial != nil {
		return r.rehearseTrial(ctx)
	}
	budget := max(r.c.Budget.MaxCandidateRuns, 1)
	used := 0
	// Supplied candidates that the model refuted double as negative controls; run up to budget-1.
	var negative *rehearsal.Trace
	for _, s := range r.plan.Supplied {
		if used >= budget-1 || len(r.plan.Candidates) == 0 && used >= budget {
			break
		}
		cr := r.cand(s.ID)
		if cr == nil || len(cr.Actions) == 0 || s.Verdict == "INVALID_SEQUENCE" || s.Verdict == "CONSTRAINT_VIOLATION" {
			continue
		}
		t, run, err := r.labRun(ctx, "supplied", s.ID, cr.Actions, rehearsal.RunOptions{StopOnFail: true})
		if err != nil {
			return err
		}
		used++
		cr.Runs = append(cr.Runs, run)
		cr.LabVerdict = labVerdict(t)
		if s.Verdict == "MODEL_UNSAFE" && cr.LabVerdict == string(domain.VerdictObservedUnsafe) && oracleDetected(t) && negative == nil {
			negative = t
			r.res.NegativeControl = "DETECTED:" + s.ID
		}
	}
	// Model candidates in rank order until one passes or the budget is spent.
	var selected *CandidateResult
	var mainTrace *rehearsal.Trace
	for i := range r.plan.Candidates {
		if used >= budget {
			r.res.Coverage.Untested = append(r.res.Coverage.Untested, fmt.Sprintf("candidates ranked %d+ not rehearsed (maxCandidateRuns=%d)", i+1, budget))
			break
		}
		pc := r.plan.Candidates[i]
		cr := r.cand(pc.ID)
		snaps := []int{}
		if pc.FirstIrreversibleIndex != nil {
			snaps = append(snaps, *pc.FirstIrreversibleIndex)
		}
		t, run, err := r.labRun(ctx, "primary", pc.ID, pc.Actions, rehearsal.RunOptions{Snapshots: snaps})
		if err != nil {
			return err
		}
		used++
		cr.Runs = append(cr.Runs, run)
		cr.LabVerdict = labVerdict(t)
		if cr.LabVerdict != "LAB_PASS" {
			continue
		}
		// Independent confirmation run with identical inputs (§8.5: two matching passes).
		t2, run2, err := r.labRun(ctx, "confirm", pc.ID, pc.Actions, rehearsal.RunOptions{})
		if err != nil {
			return err
		}
		cr.Runs = append(cr.Runs, run2)
		if v := labVerdict(t2); v != "LAB_PASS" {
			cr.LabVerdict = string(domain.VerdictInconclusive)
			cr.Notes = append(cr.Notes, "confirmation run did not match the first pass ("+v+"): classified flaky/inconclusive")
			continue
		}
		selected, mainTrace = cr, t
		break
	}
	// Negative control: a model counterexample must be detected by the lab oracle.
	if selected != nil && negative == nil {
		if cx := r.negativeCounterexample(); cx != nil {
			t, run, err := r.labRun(ctx, "negative-control", cx.ID, cx.Actions, rehearsal.RunOptions{StopOnFail: true})
			if err != nil {
				return err
			}
			selected.Runs = append(selected.Runs, run)
			switch {
			case oracleDetected(t):
				r.res.NegativeControl = "DETECTED:" + cx.ID
			case t.InfraError != "" || t.Status() == oracle.Fail:
				// Infra error or a step failure without an invariant failure: sensitivity not shown.
				r.res.NegativeControl = "INCONCLUSIVE:" + cx.ID
			default:
				r.res.NegativeControl = "MISSED:" + cx.ID
			}
		} else {
			r.res.NegativeControl = "UNAVAILABLE"
		}
	}
	if selected == nil {
		return nil
	}
	if err := r.stage(ctx, domain.StateRecoveryTesting, "test recovery at checkpoints"); err != nil {
		return err
	}
	selected.Recovery = r.recovery(ctx, selected, mainTrace, r.checkpoints(selected))
	return nil
}

// rehearseTrial runs on-demand recovery trials (RL-FR-29): the requested candidate once (its
// trace is the reference for recovery), then recovery at the requested checkpoints. A candidate
// that is no longer in the plan, or whose actions changed since the parent campaign, is not run.
func (r *run) rehearseTrial(ctx context.Context) error {
	tr := r.c.Trial
	var pc *compiler.PlannedCandidate
	for i := range r.plan.Candidates {
		if r.plan.Candidates[i].ID == tr.Candidate {
			pc = &r.plan.Candidates[i]
		}
	}
	cr := r.cand(tr.Candidate)
	if pc == nil || cr == nil {
		r.res.Coverage.Untested = append(r.res.Coverage.Untested, "recovery trials: candidate "+tr.Candidate+" is not a model candidate of this plan; nothing was run")
		return nil
	}
	if len(tr.Actions) > 0 && !slices.Equal(tr.Actions, cr.Actions) {
		r.res.Coverage.Untested = append(r.res.Coverage.Untested, "recovery trials: candidate "+tr.Candidate+" has different actions than in campaign "+tr.Parent+"; nothing was run")
		return nil
	}
	snaps := []int{}
	if pc.FirstIrreversibleIndex != nil {
		snaps = append(snaps, *pc.FirstIrreversibleIndex)
	}
	t, run, err := r.labRun(ctx, "primary", pc.ID, pc.Actions, rehearsal.RunOptions{Snapshots: snaps})
	if err != nil {
		return err
	}
	cr.Runs = append(cr.Runs, run)
	cr.LabVerdict = labVerdict(t)
	if cr.LabVerdict != "LAB_PASS" {
		cr.Notes = append(cr.Notes, "recovery trials: the reference run did not pass ("+cr.LabVerdict+"); recovery was not tested")
		return nil
	}
	if err := r.stage(ctx, domain.StateRecoveryTesting, "test recovery at checkpoints"); err != nil {
		return err
	}
	ks := tr.Checkpoints
	if len(ks) == 0 {
		ks = r.checkpoints(cr)
	}
	cr.Recovery = r.recovery(ctx, cr, t, ks)
	return nil
}

func (r *run) negativeCounterexample() *compiler.Counterexample {
	// Prefer violations the lab can observe directly (schema/data/channel) over reducer-only ones.
	order := map[string]int{"schemaCompat": 0, "dataCompleteness": 1, "channelCompat": 2, "flagGuards": 3, "availability": 9}
	cxs := slices.Clone(r.plan.Counterexamples)
	sort.SliceStable(cxs, func(i, j int) bool { return order[cxs[i].Violation.Kind] < order[cxs[j].Violation.Kind] })
	for _, cx := range cxs {
		if order[cx.Violation.Kind] < 9 {
			return &cx
		}
	}
	return nil
}

func (r *run) checkpoints(cr *CandidateResult) []int {
	n := len(cr.Actions)
	var ks []int
	if r.spec.Recovery != nil && len(r.spec.Recovery.Checkpoints) > 0 {
		for _, k := range r.spec.Recovery.Checkpoints {
			if k >= 1 && k <= n {
				ks = append(ks, k)
			}
		}
	} else {
		// Default: just before and just after the first irreversible step.
		b := n
		if cr.FirstIrreversibleIdx != nil {
			b = *cr.FirstIrreversibleIdx
		}
		if b >= 1 {
			ks = append(ks, b)
		}
		if b+1 <= n {
			ks = append(ks, b+1)
		}
	}
	slices.Sort(ks)
	return slices.Compact(ks)
}

func (r *run) recovery(ctx context.Context, cr *CandidateResult, main *rehearsal.Trace, ks []int) []rehearsal.Recovery {
	out := make([]rehearsal.Recovery, len(ks))
	sem := make(chan struct{}, max(r.c.Budget.ParallelLabs, 1))
	var wg sync.WaitGroup
	for i, k := range ks {
		safe, detail := true, ""
		if k-1 < len(cr.Steps) {
			st := cr.Steps[k-1]
			safe = st.ModelRollbackSafe
			for _, v := range st.ModelRollbackViolations {
				detail += v.Invariant + ": " + v.Detail + "; "
			}
		}
		wg.Add(1)
		go func(i, k int, safe bool, detail string) {
			defer wg.Done()
			defer func() {
				if p := recover(); p != nil {
					out[i] = rehearsal.Recovery{AfterSteps: k, Verdict: domain.RecoveryUnknown, Method: fmt.Sprintf("internal error: %v", p)}
				}
			}()
			sem <- struct{}{}
			defer func() { <-sem }()
			rec := r.env.TestRecovery(ctx, rehearsal.RecoveryInput{Actions: cr.Actions, AfterSteps: k, ModelRollbackSafe: safe, ModelDetail: detail,
				FirstIrreversible: cr.FirstIrreversibleIdx, Main: main, LabPrefix: fmt.Sprintf("%s-k%d", strings.TrimPrefix(r.c.ID, "cmp_")[:10], k), AllowForward: true})
			for j := range rec.Trials {
				if rec.Trials[j].Trace != nil {
					b, _ := json.Marshal(rec.Trials[j].Trace)
					if ref, err := storage.PutBytes(context.WithoutCancel(ctx), r.e.CAS, b); err == nil {
						rec.Trials[j].Detail += " (trace " + ref + ")"
					}
					rec.Trials[j].Trace = nil
				}
			}
			out[i] = rec
			_ = r.putRecord(context.WithoutCancel(ctx), storage.KindRecoveryTrial, map[string]any{"candidate": cr.ID, "recovery": rec})
			r.e.event(context.WithoutCancel(ctx), r.c, "recovery", map[string]any{"candidate": cr.ID, "afterSteps": k, "verdict": rec.Verdict, "method": rec.Method})
		}(i, k, safe, detail)
	}
	wg.Wait()
	return out
}

// decide derives candidate and campaign verdicts and the gate decision. Never weakens UNKNOWN.
func (r *run) decide(labOK, forward bool) {
	res := r.res
	p := r.plan
	var recov []domain.RecoveryVerdict
	// Components outside the model or the lab were never verified: they are UNKNOWN coverage and keep
	// every candidate away from TESTED_PASS (RL-FR-10, RL-FR-26, RL-T-09).
	unmodeled := r.unmodeled()
	res.Coverage.Gaps = append(res.Coverage.Gaps, unmodeled...)
	switch {
	case p.Verdict == "INVALID_INPUT":
		res.Verdict = domain.VerdictInconclusive
	case !labOK:
		if len(p.Candidates) > 0 && !allModelUnknown(p.Candidates) {
			res.Verdict = domain.VerdictModelOnly
		} else if len(p.Candidates) > 0 {
			// Only unknown-tainted paths: the model did not find a plan it could check.
			res.Verdict = domain.VerdictInconclusive
		} else if p.Verdict == "NO_MODEL_PLAN" {
			res.Verdict = domain.VerdictModelUnsafe
		} else {
			res.Verdict = domain.VerdictInconclusive
		}
	default:
		var sel *CandidateResult
		anyUnsafe, anyInfra, anyRun := false, false, false
		for i := range res.Candidates {
			cr := &res.Candidates[i]
			if cr.LabVerdict == "NOT_RUN" {
				continue
			}
			anyRun = true
			switch cr.LabVerdict {
			case string(domain.VerdictObservedUnsafe):
				anyUnsafe = true
			case string(domain.VerdictInfraError):
				anyInfra = true
			}
			if cr.Origin != "model" || cr.LabVerdict != "LAB_PASS" {
				continue
			}
			ok := true
			if res.Coverage.Model != "MODEL_CHECKED" || cr.Coverage == "MODEL_UNKNOWN" {
				ok = false
				cr.Notes = append(cr.Notes, "model coverage has unknowns: lab pass cannot become TESTED_PASS")
			}
			if len(unmodeled) > 0 {
				ok = false
				names := make([]string, 0, len(unmodeled))
				for _, g := range unmodeled {
					names = append(names, g.Subject)
				}
				cr.Notes = append(cr.Notes, "unmodelled components were not verified (UNKNOWN): "+strings.Join(names, ", ")+"; lab pass cannot become TESTED_PASS")
			}
			if !strings.HasPrefix(res.NegativeControl, "DETECTED:") {
				ok = false
				cr.Notes = append(cr.Notes, "negative control "+res.NegativeControl+": oracle sensitivity not demonstrated")
			}
			for _, rv := range cr.Recovery {
				recov = append(recov, rv.Verdict)
			}
			if ok {
				cr.LabVerdict = string(domain.VerdictTestedPass)
				if sel == nil {
					sel = cr
				}
			} else {
				cr.LabVerdict = string(domain.VerdictInconclusive)
			}
		}
		switch {
		case sel != nil:
			res.Verdict = domain.VerdictTestedPass
			id := sel.ID
			res.SelectedCandidate = &id
		case len(p.Candidates) == 0 && p.Verdict == "NO_MODEL_PLAN":
			res.Verdict = domain.VerdictModelUnsafe
		case !anyRun:
			res.Verdict = domain.VerdictInconclusive
		case anyInfra && !anyUnsafe:
			res.Verdict = domain.VerdictInfraError
		case r.allModelCandidatesUnsafe():
			res.Verdict = domain.VerdictNoTestedPlan
		default:
			res.Verdict = domain.VerdictInconclusive
		}
	}
	if res.Verdict != domain.VerdictTestedPass && len(p.Candidates) == 0 && p.Verdict == "NO_MODEL_PLAN" {
		res.Verdict = domain.VerdictModelUnsafe
	}
	res.Gate = r.pol.Decide(policy.GateInput{Verdict: res.Verdict, Recovery: recov, ForwardOnlyOK: forward, SignatureValid: true, ScopeMatches: true})
	if r.c.Trial != nil {
		// On-demand recovery trials answer "does recovery work at these checkpoints", not "is the
		// rollout safe": they never select a candidate and never gate as pass (RL-FR-29).
		tr := *r.c.Trial
		res.Trial = &tr
		res.SelectedCandidate = nil
		for i := range res.Candidates {
			if res.Candidates[i].LabVerdict == string(domain.VerdictTestedPass) {
				res.Candidates[i].LabVerdict = "LAB_PASS"
			}
		}
		res.Verdict = domain.VerdictInconclusive
		res.Gate = policy.GateDecision{Passed: false, ExitCode: policy.ExitInconclusive, Mode: r.pol.Gate.Mode, Outcome: "RECOVERY_TRIALS_ONLY",
			Reason: "recovery trials of candidate " + tr.Candidate + " from campaign " + tr.Parent + "; the rollout gate is decided by the original campaign"}
		if r.pol.Gate.Mode == "advisory" {
			res.Gate.ExitCode, res.Gate.Outcome = policy.ExitOK, "ADVISORY_RECOVERY_TRIALS_ONLY"
		}
	}
	res.State = domain.StateCompleted
	res.FinishedAt = domain.Now()
}

// unmodeled lists the components that neither the model nor the lab covered as UNKNOWN coverage gaps:
// compiler.Build model gaps (inventory unknowns without a model subject) and lab.Unmodeled notes from
// the lab topology (out-of-scope jobs, unsupported roles, unpinned out-of-scope services).
func (r *run) unmodeled() []compiler.CoverageGap {
	var out []compiler.CoverageGap
	for _, g := range r.gaps {
		out = append(out, compiler.CoverageGap{Kind: "unmodeledInventory", Subject: g.Subject, Detail: lab.UnknownNotePrefix + g.Reason})
	}
	for _, n := range lab.Unmodeled(append(append([]string(nil), r.notes...), r.labNotes.list()...)) {
		out = append(out, compiler.CoverageGap{Kind: "unmodeledLabComponent", Subject: labSubject(n), Detail: n})
	}
	return out
}

// labSubject extracts "<kind> <name>" from an "UNKNOWN: out-of-scope <kind> <name> ..." lab note.
func labSubject(note string) string {
	f := strings.Fields(strings.TrimPrefix(note, lab.UnknownNotePrefix))
	if len(f) >= 3 && f[0] == "out-of-scope" {
		return f[1] + " " + f[2]
	}
	return strings.TrimPrefix(note, lab.UnknownNotePrefix)
}

func allModelUnknown(cs []compiler.PlannedCandidate) bool {
	for _, c := range cs {
		if c.Coverage != "MODEL_UNKNOWN" {
			return false
		}
	}
	return true
}

func (r *run) allModelCandidatesUnsafe() bool {
	n := 0
	for _, c := range r.res.Candidates {
		if c.Origin == "model" && c.LabVerdict != "NOT_RUN" {
			n++
			if c.LabVerdict != string(domain.VerdictObservedUnsafe) {
				return false
			}
		}
	}
	return n > 0
}

func (r *run) storeResult(ctx context.Context, state domain.CampaignState) error {
	r.res.State = state
	if r.res.FinishedAt.IsZero() {
		r.res.FinishedAt = domain.Now()
	}
	normalizeResultArrays(r.res)
	if err := releases.ValidateJSON("result/campaign-result.v1.schema.json", r.res); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r.res, "", "  ")
	if err != nil {
		return err
	}
	d, err := storage.PutBytes(ctx, r.e.CAS, b)
	if err != nil {
		return err
	}
	sum := &Summary{Candidates: len(r.res.Candidates), Counterexamples: len(r.res.Counterexamples), Gate: r.res.Gate}
	if r.res.SelectedCandidate != nil {
		sum.SelectedCandidate = *r.res.SelectedCandidate
	}
	c, err := r.e.mutateF(ctx, r.c.Project, r.c.ID, r.fence, func(x *Campaign) error {
		x.ResultDigest, x.Summary = d, sum
		days := r.pol.Retention.EvidenceDays
		if days <= 0 {
			days = DefaultEvidenceDays
		}
		x.RetainUntil = domain.Now().Add(time.Duration(days) * 24 * time.Hour)
		return nil
	})
	if err != nil {
		return err
	}
	r.c = c
	if !r.cxStored {
		r.cxStored = true
		for _, cx := range r.res.Counterexamples {
			_ = r.putRecord(ctx, storage.KindCounterexample, cx)
		}
	}
	return nil
}

func (r *run) compareReplay() *ReplayReport {
	sp := r.c.Replay
	rep := &ReplayReport{Bundle: sp.Bundle, IRDigestMatch: sp.IRDigest == r.plan.IRDigest, VerdictMatch: sp.Verdict == string(r.res.Verdict), InputsMatch: true}
	if !rep.IRDigestMatch {
		rep.Differences = append(rep.Differences, fmt.Sprintf("IR digest %s != bundle %s", r.plan.IRDigest, sp.IRDigest))
	}
	if !rep.VerdictMatch {
		rep.Differences = append(rep.Differences, fmt.Sprintf("verdict %s != bundle %s", r.res.Verdict, sp.Verdict))
	}
	if r.rel != nil && r.rel.Resolved != nil {
		if sp.ReleaseSpecDigest != "" && sp.ReleaseSpecDigest != r.rel.Resolved.SpecDigest {
			rep.InputsMatch = false
			rep.Differences = append(rep.Differences, fmt.Sprintf("release spec digest %s != bundle %s", r.rel.Resolved.SpecDigest, sp.ReleaseSpecDigest))
		}
		if sp.ReleaseDigest != "" && sp.ReleaseDigest != r.rel.Resolved.Digest {
			rep.InputsMatch = false
			rep.Differences = append(rep.Differences, fmt.Sprintf("release digest %s != bundle %s", r.rel.Resolved.Digest, sp.ReleaseDigest))
		}
	}
	cr := r.bundleCandidate()
	if len(sp.Actions) == 0 {
		// An empty bundle plan only matches a replay that also has no plan actions.
		rep.PlanMatch = cr == nil || len(cr.Actions) == 0
	} else {
		rep.PlanMatch = cr != nil && slices.Equal(cr.Actions, sp.Actions)
	}
	if !rep.PlanMatch {
		var got []string
		if cr != nil {
			got = cr.Actions
		}
		rep.Differences = append(rep.Differences, fmt.Sprintf("selected plan %v != bundle plan %v", got, sp.Actions))
	}
	rep.Matches = rep.IRDigestMatch && rep.PlanMatch && rep.VerdictMatch && rep.InputsMatch
	return rep
}

// normalizeResultArrays keeps the array and map fields that the result schema and the SDK types
// declare as arrays/objects from being serialized as JSON null (a supplied candidate has no
// planner actions, a checkpoint may have no trials yet) (RL-FR-29, SD-04).
func normalizeResultArrays(res *Result) {
	if res.Candidates == nil {
		res.Candidates = []CandidateResult{}
	}
	for i := range res.Candidates {
		c := &res.Candidates[i]
		if c.Actions == nil {
			c.Actions = []string{}
		}
		for j := range c.Recovery {
			if c.Recovery[j].Trials == nil {
				c.Recovery[j].Trials = []rehearsal.Trial{}
			}
		}
	}
	if res.Coverage.Gaps == nil {
		res.Coverage.Gaps = []compiler.CoverageGap{}
	}
	if res.Digests == nil {
		res.Digests = map[string]string{}
	}
}
