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
}

func (e *Engine) execute(ctx context.Context, c *Campaign) {
	r := &run{e: e, c: c, started: domain.Now()}
	defer func() {
		if r.dir != "" {
			_ = os.RemoveAll(r.dir)
		}
	}()
	wall := time.Duration(max(c.Budget.MaxWallSeconds, 60)) * time.Second
	ctx, cancel := context.WithTimeout(ctx, wall)
	defer cancel()
	err := r.pipeline(ctx)
	bg := context.WithoutCancel(ctx)
	cur, _, gerr := e.Get(bg, c.Project, c.ID)
	if gerr != nil {
		return
	}
	switch {
	case err == nil:
		return
	case cur.CancelRequested || errors.Is(err, errCancelled):
		if cur.State != domain.StateCancelling {
			cur, _ = e.setState(bg, cur, domain.StateCancelling, "cancelled")
		}
		if cur != nil {
			_, _ = e.finish(bg, cur, domain.StateCancelled, domain.VerdictInconclusive, nil)
		}
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		if r.res != nil {
			r.res.Verdict = domain.VerdictInconclusive
			_ = r.storeResult(bg, domain.StateBudgetExhausted)
		}
		_, _ = e.finish(bg, cur, domain.StateBudgetExhausted, domain.VerdictInconclusive, &ErrorInfo{Code: domain.CodeResourceLimit, Message: "wall-clock budget exhausted; best result so far recorded"})
	default:
		_, _ = e.fail(bg, cur, err)
	}
}

func (r *run) stage(ctx context.Context, to domain.CampaignState, reason string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c, err := r.e.setState(ctx, r.c, to, reason)
	if err != nil {
		return err
	}
	r.c = c
	return nil
}

func (r *run) pipeline(ctx context.Context) error {
	e := r.e
	var err error
	if r.rel, err = e.GetRelease(ctx, r.c.Project, r.c.Release); err != nil {
		return err
	}
	if r.reg, r.dir, err = e.materialize(ctx, r.rel); err != nil {
		return err
	}
	r.spec = r.rel.Resolved.Spec
	r.pol = e.policyFor(r.reg, r.spec.PolicyRef)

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
	r.c, err = e.mutate(ctx, r.c.Project, r.c.ID, func(x *Campaign) error { x.PlanDigest = pd; x.GraphDigest = pd; return nil })
	if err != nil {
		return err
	}
	e.event(ctx, r.c, "planned", map[string]any{"verdict": plan.Verdict, "states": plan.Stats.StatesExplored, "candidates": len(plan.Candidates), "counterexamples": len(plan.Counterexamples)})
	r.res = r.newResult()

	labOK := r.c.Mode == "full"
	var rt lab.Runtime
	if labOK && e.Runtime != nil {
		if rt, err = e.Runtime(); err != nil {
			r.res.Coverage.Untested = append(r.res.Coverage.Untested, "lab runtime unavailable: "+err.Error())
			labOK = false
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
		r.res.Coverage.Untested = append(r.res.Coverage.Untested, r.notes...)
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
	r.decide(labOK)
	if r.c.Replay != nil {
		r.res.Replay = r.compareReplay()
	}
	// PACKAGING
	if err := r.stage(ctx, domain.StatePackaging, "store result and bundle"); err != nil {
		return err
	}
	if err := r.storeResult(ctx, domain.StateCompleted); err != nil {
		return err
	}
	if err := r.packageBundle(ctx); err != nil {
		r.res.Coverage.Untested = append(r.res.Coverage.Untested, "bundle not produced: "+err.Error())
	}
	_, err = e.finish(ctx, r.c, domain.StateCompleted, r.res.Verdict, nil)
	return err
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
		res.Candidates = append(res.Candidates, CandidateResult{ID: cand.ID, Origin: "model", Rank: cand.Rank, Actions: cand.Actions, Steps: cand.Steps,
			ModelVerdict: "MODEL_PASS", LabVerdict: "NOT_RUN", Coverage: cand.Coverage, FirstIrreversibleIdx: cand.FirstIrreversibleIndex,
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
		if s.Verdict == "MODEL_UNSAFE" && cr.LabVerdict == string(domain.VerdictObservedUnsafe) && negative == nil {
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
			if t.Status() == oracle.Fail {
				r.res.NegativeControl = "DETECTED:" + cx.ID
			} else {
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
	selected.Recovery = r.recovery(ctx, selected, mainTrace)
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

func (r *run) recovery(ctx context.Context, cr *CandidateResult, main *rehearsal.Trace) []rehearsal.Recovery {
	ks := r.checkpoints(cr)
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
func (r *run) decide(labOK bool) {
	res := r.res
	p := r.plan
	var recov []domain.RecoveryVerdict
	switch {
	case p.Verdict == "INVALID_INPUT":
		res.Verdict = domain.VerdictInconclusive
	case !labOK:
		if len(p.Candidates) > 0 {
			res.Verdict = domain.VerdictModelOnly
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
	forward := r.pol.Recovery.AllowForwardOnly || (r.spec.Recovery != nil && r.spec.Recovery.AllowForwardOnly)
	res.Gate = r.pol.Decide(policy.GateInput{Verdict: res.Verdict, Recovery: recov, ForwardOnlyOK: forward, SignatureValid: true, ScopeMatches: true})
	res.State = domain.StateCompleted
	res.FinishedAt = domain.Now()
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
	c, err := r.e.mutate(ctx, r.c.Project, r.c.ID, func(x *Campaign) error {
		x.ResultDigest, x.Summary = d, sum
		return nil
	})
	if err == nil {
		r.c = c
	}
	for _, cx := range r.res.Counterexamples {
		_ = r.putRecord(ctx, storage.KindCounterexample, cx)
	}
	return err
}

func (r *run) compareReplay() *ReplayReport {
	sp := r.c.Replay
	rep := &ReplayReport{Bundle: sp.Bundle, IRDigestMatch: sp.IRDigest == r.plan.IRDigest, VerdictMatch: sp.Verdict == string(r.res.Verdict)}
	if !rep.IRDigestMatch {
		rep.Differences = append(rep.Differences, fmt.Sprintf("IR digest %s != bundle %s", r.plan.IRDigest, sp.IRDigest))
	}
	if !rep.VerdictMatch {
		rep.Differences = append(rep.Differences, fmt.Sprintf("verdict %s != bundle %s", r.res.Verdict, sp.Verdict))
	}
	rep.PlanMatch = len(sp.Actions) == 0
	if cr := r.bundleCandidate(); cr != nil && len(sp.Actions) > 0 {
		rep.PlanMatch = slices.Equal(cr.Actions, sp.Actions)
		if !rep.PlanMatch {
			rep.Differences = append(rep.Differences, fmt.Sprintf("selected plan %v != bundle plan %v", cr.Actions, sp.Actions))
		}
	}
	rep.Matches = rep.IRDigestMatch && rep.PlanMatch && rep.VerdictMatch
	return rep
}
