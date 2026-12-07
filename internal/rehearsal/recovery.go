package rehearsal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// Trial is the summary of one recovery attempt.
type Trial struct {
	Method string        `json:"method"` // rollback|reverse|forward|restore
	Status oracle.Status `json:"status"`
	Detail string        `json:"detail"`
	Lab    string        `json:"lab,omitempty"`
	Trace  *Trace        `json:"trace,omitempty"`
}

// Recovery is the tested recovery verdict at one checkpoint.
type Recovery struct {
	AfterSteps        int                    `json:"afterSteps"`
	Verdict           domain.RecoveryVerdict `json:"verdict"`
	Method            string                 `json:"method,omitempty"`
	ModelRollbackSafe bool                   `json:"modelRollbackSafe"`
	DeclaredLoss      []string               `json:"declaredLoss,omitempty"`
	Trials            []Trial                `json:"trials"`
}

// RecoveryInput describes what is known about the checkpoint from the model and the main run.
type RecoveryInput struct {
	Actions           []string
	AfterSteps        int
	ModelRollbackSafe bool
	ModelDetail       string
	FirstIrreversible *int // 0-based step index of the first irreversible action
	Main              *Trace
	LabPrefix         string
	AllowForward      bool
}

func (e *Env) services() []string {
	var out []string
	for _, s := range e.Inventory.Services {
		if s.NewImage != s.OldImage {
			out = append(out, s.Name)
		}
	}
	return out
}

// trial replays the prefix in a fresh lab and then runs fn followed by a recovery window.
func (e *Env) trial(ctx context.Context, labID string, prefix []string, snapAt []int,
	fn func(s *session) (map[string]bool, error)) (*Trace, oracle.Status, string) {
	s, err := e.open(ctx, labID)
	if err != nil {
		return &Trace{LabID: labID, InfraError: err.Error()}, oracle.Inconclusive, "lab: " + err.Error()
	}
	defer s.close(ctx)
	s.trace.Actions = prefix
	e.drive(ctx, s, prefix, RunOptions{Snapshots: snapAt})
	if s.trace.InfraError != "" || s.trace.CompletedTo < len(prefix) {
		return s.trace, oracle.Inconclusive, "prefix replay did not complete: " + s.trace.InfraError + s.trace.Failure
	}
	excluded, err := fn(s)
	if err != nil {
		if recoveryErrStatus(err) != oracle.Fail {
			// The lab could not carry out the recovery action: not a tested result (RL-NFR-06).
			s.trace.InfraError = err.Error()
			return s.trace, oracle.Inconclusive, "recovery action not completed: " + err.Error()
		}
		s.trace.Failure = err.Error()
		s.window(ctx, len(prefix), len(prefix), true, excluded)
		return s.trace, oracle.Fail, err.Error()
	}
	st, d := recoveryRounds(ctx, func(round int) []oracle.Result {
		s.recoveryRound = round
		return s.window(ctx, len(prefix), len(prefix), true, excluded).Results
	})
	return s.trace, st, d
}

// recoveryRounds runs the recovery window and judges it. A recovery is judged on the recovery
// window only; final-phase invariants do not apply. A window in which some invariant only lacked
// samples is extended by a bounded number of further deterministic rounds; every invariant must be
// evaluated and pass across them. A FAIL, a non-sparse gap or cancellation ends the extension.
func recoveryRounds(ctx context.Context, win func(round int) []oracle.Result) (oracle.Status, string) {
	var rs []oracle.Result
	for round := 0; round <= maxRecoveryExtraRounds; round++ {
		rs = append(rs, win(round)...)
		if !needsMoreSamples(rs) || ctx.Err() != nil {
			break
		}
	}
	return judgeRecovery(rs)
}

// maxRecoveryExtraRounds bounds how often a sparse recovery window is extended.
const maxRecoveryExtraRounds = 3

// needsMoreSamples reports whether the recovery results are inconclusive only because some
// invariant had too few samples (no failure, no non-sparse gap).
func needsMoreSamples(rs []oracle.Result) bool {
	if st, _ := judgeRecovery(rs); st != oracle.Inconclusive {
		return false
	}
	for _, r := range rs {
		if r.Status == oracle.Fail || (r.Status == oracle.Inconclusive && !r.Sparse) {
			return false
		}
	}
	for _, r := range rs {
		if r.Status == oracle.Inconclusive {
			return true
		}
	}
	return false
}

// recoveryErrStatus classifies an error of a recovery action: a failing approved step (migration,
// reverse script) or a recovered replica that never became healthy is an observed FAIL; anything
// else (runtime, exec, missing snapshot, cancellation) is INCONCLUSIVE, never a tested result.
func recoveryErrStatus(err error) oracle.Status {
	var sf *stepFailure
	if errors.As(err, &sf) {
		return oracle.Fail
	}
	var uh *unhealthyError
	if errors.As(err, &uh) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return oracle.Fail
	}
	return oracle.Inconclusive
}

// judgeRecovery folds the results of the single recovery window per invariant with the same rule as
// a full run (oracle.AggregateWindows): every applicable invariant must have been evaluated and
// passed. An invariant that was only sparse in the window was never checked after the recovery,
// so the trial is INCONCLUSIVE, never PASS (RL-FR-21, RL-FR-23).
func judgeRecovery(rs []oracle.Result) (oracle.Status, string) {
	by := map[string][]oracle.Result{}
	var order []string
	for _, r := range rs {
		if _, ok := by[r.Invariant]; !ok {
			order = append(order, r.Invariant)
		}
		by[r.Invariant] = append(by[r.Invariant], r)
	}
	st := oracle.Pass
	var unevaluated []string
	applicable := 0
	for _, id := range order {
		group := by[id]
		na := true
		for _, r := range group {
			if r.Status != oracle.NotApplicable {
				na = false
			}
		}
		if na {
			continue
		}
		applicable++
		switch oracle.AggregateWindows(group) {
		case oracle.Fail:
			for _, r := range group {
				if r.Status == oracle.Fail {
					return oracle.Fail, fmt.Sprintf("%s: %s", r.Invariant, r.Detail)
				}
			}
		case oracle.Inconclusive:
			st = oracle.Inconclusive
			unevaluated = append(unevaluated, fmt.Sprintf("%s (%s)", id, group[len(group)-1].Detail))
		}
	}
	if applicable == 0 {
		return oracle.Inconclusive, "no invariant applied to the recovery window"
	}
	if st != oracle.Pass {
		return st, "not evaluated in the recovery window: " + strings.Join(unevaluated, "; ")
	}
	return oracle.Pass, "recovery window evaluated"
}

// reversalLoss lists what the reverse scripts of the migrations applied in prefix destroy (dropped
// columns or tables, deleting DML, unparsed statements). A non-empty result means the reversal is not
// lossless: data written by later steps may be destroyed, so it can never be claimed as a
// ROLLBACK_TESTED (RL-FR-23).
func (e *Env) reversalLoss(prefix []string) ([]string, error) {
	var out []string
	s := &session{env: e}
	for _, a := range prefix {
		id, ok := strings.CutPrefix(a, "migrate:")
		if !ok {
			continue
		}
		r, err := s.recipe(id)
		if err != nil {
			return nil, err
		}
		var down string
		switch ad, ok := e.Registry.Adapted[r.ID]; {
		case r.Reversible != "":
			f, err := e.Registry.ReadFile(r.Reversible)
			if err != nil {
				return nil, err
			}
			down = string(f.Data)
		case ok && ad.Rollback != "":
			down = ad.Rollback
		default:
			continue
		}
		for _, eff := range inventory.DestructiveEffects(down) {
			out = append(out, id+": "+eff)
		}
	}
	return out, nil
}

// stopAllReplicas stops every application replica before a restore: the restore terminates their
// database sessions, and the recovered topology is started fresh afterwards.
func (e *Env) stopAllReplicas(ctx context.Context, s *session) error {
	for _, svc := range e.Inventory.Services {
		for _, in := range s.l.Replicas(svc.Name, "") {
			if err := e.Runtime.StopReplica(ctx, s.l, in); err != nil {
				return err
			}
		}
	}
	return nil
}

// startOldTopology starts exactly the declared old topology of every service.
func (e *Env) startOldTopology(ctx context.Context, s *session) error {
	for _, svc := range e.Inventory.Services {
		for i := 0; i < max(svc.OldReplicas, 1); i++ {
			if err := s.startReplica(ctx, svc.Name, "old"); err != nil {
				return err
			}
		}
	}
	return nil
}

// declareRestoreLoss removes the acks written after the snapshot from the session ledger (so the
// recovery window never plans reads of writes known to be gone) and returns them as declared loss,
// keyed by ledger entry (workload.Ack.Ref) so a new write that reuses a lost id is still checked.
func declareRestoreLoss(l *workload.Ledger, snapAt int) (map[string]bool, []string) {
	ex := map[string]bool{}
	var lost []string
	for _, a := range l.Drop(func(a workload.Ack) bool { return a.Step > snapAt }) {
		ex[a.Ref()] = true
		lost = append(lost, fmt.Sprintf("%s (step %d, %s)", a.ID, a.Step, a.Action))
	}
	return ex, lost
}

func (e *Env) rollbackAll(ctx context.Context, s *session) error {
	for _, svc := range e.services() {
		if len(s.l.Replicas(svc, "new")) == 0 {
			continue
		}
		if err := s.apply(ctx, 0, "rollback:"+svc); err != nil {
			return err
		}
	}
	return nil
}

// TestRecovery runs the recovery ladder at one checkpoint: rollback, reverse migrations + rollback,
// forward completion, restore with declared loss (RL-FR-22, RL-FR-23). The first tested method wins.
func (e *Env) TestRecovery(ctx context.Context, in RecoveryInput) Recovery {
	k := in.AfterSteps
	prefix := in.Actions[:k]
	rec := Recovery{AfterSteps: k, ModelRollbackSafe: in.ModelRollbackSafe}
	anyFail := false
	add := func(t Trial) {
		if t.Status == oracle.Fail {
			anyFail = true
		}
		rec.Trials = append(rec.Trials, t)
	}
	// 1. Plain rollback (only when the model does not already refute it).
	if in.ModelRollbackSafe {
		tr, st, d := e.trial(ctx, fmt.Sprintf("%s-r%d-rb", in.LabPrefix, k), prefix, nil, func(s *session) (map[string]bool, error) {
			return nil, e.rollbackAll(ctx, s)
		})
		add(Trial{Method: "rollback", Status: st, Detail: d, Lab: tr.LabID, Trace: tr})
		if st == oracle.Pass {
			rec.Verdict, rec.Method = domain.RecoveryRollbackTested, "rollback"
			return rec
		}
	} else {
		add(Trial{Method: "rollback", Status: oracle.Fail, Detail: "refuted by the model: " + in.ModelDetail})
	}
	// 2. Reverse migrations then rollback (only lossless reversals count as a rollback).
	var applied []string
	lossless := true
	destroyed, rerr := e.reversalLoss(prefix)
	for _, a := range prefix {
		if len(a) > 8 && a[:8] == "migrate:" {
			id := a[8:]
			applied = append(applied, id)
			for _, m := range e.Inventory.Migrations {
				if m.ID == id && len(m.Removes) > 0 {
					lossless = false
				}
			}
		}
	}
	if len(applied) > 0 && lossless && (rerr != nil || len(destroyed) > 0) {
		// Not run: its success could only ever be a lossy reversal, which is not a rollback.
		why := strings.Join(destroyed, "; ")
		if rerr != nil {
			why = rerr.Error()
		}
		add(Trial{Method: "reverse", Status: oracle.Inconclusive,
			Detail: "not a lossless reversal; the reverse migrations destroy data later steps may have written: " + why})
		lossless = false
	}
	if len(applied) > 0 && lossless {
		hasReverse := false
		for _, id := range applied {
			if r, err := (&session{env: e}).recipe(id); err == nil && (r.Reversible != "" || e.Registry.Adapted[r.ID].Rollback != "") {
				hasReverse = true
			}
		}
		if hasReverse {
			tr, st, d := e.trial(ctx, fmt.Sprintf("%s-r%d-rev", in.LabPrefix, k), prefix, nil, func(s *session) (map[string]bool, error) {
				if err := e.rollbackAll(ctx, s); err != nil {
					return nil, err
				}
				rev := slices.Clone(applied)
				slices.Reverse(rev)
				for _, id := range rev {
					if _, err := s.reverse(ctx, id); err != nil {
						return nil, err
					}
				}
				return nil, nil
			})
			add(Trial{Method: "reverse", Status: st, Detail: d, Lab: tr.LabID, Trace: tr})
			if st == oracle.Pass {
				rec.Verdict, rec.Method = domain.RecoveryRollbackTested, "reverse-migrations"
				return rec
			}
		}
	}
	// 3. Forward: the remaining plan was executed in the main run and passed.
	if in.AllowForward && in.Main != nil && in.Main.CompletedTo == len(in.Actions) {
		st := in.Main.Status()
		add(Trial{Method: "forward", Status: st, Detail: fmt.Sprintf("main run completed steps %d..%d", k+1, len(in.Actions)), Lab: in.Main.LabID})
		if st == oracle.Pass {
			rec.Verdict, rec.Method = domain.RecoveryForwardTested, "forward"
			return rec
		}
	}
	// 4. Restore from the last snapshot before the barrier, declaring the loss of later writes.
	snapAt := 0
	if in.FirstIrreversible != nil && *in.FirstIrreversible < k {
		snapAt = *in.FirstIrreversible // after this many steps = just before the barrier step
	}
	var lost []string
	tr, st, d := e.trial(ctx, fmt.Sprintf("%s-r%d-rs", in.LabPrefix, k), prefix, []int{snapAt}, func(s *session) (map[string]bool, error) {
		dump := s.trace.Snapshots[snapAt]
		if dump == nil {
			return nil, domain.E(domain.CodeInternal, "no snapshot at step %d", snapAt)
		}
		if err := e.stopAllReplicas(ctx, s); err != nil {
			return nil, err
		}
		if err := s.restore(ctx, dump); err != nil {
			return nil, err
		}
		// Declare the loss as soon as the data is gone, so that a failure-path window (a recovered
		// replica that never becomes healthy) does not report the declared-lost writes as lost acks.
		var ex map[string]bool
		ex, lost = declareRestoreLoss(s.ledger, snapAt)
		if err := e.startOldTopology(ctx, s); err != nil {
			return ex, err
		}
		return ex, nil
	})
	add(Trial{Method: "restore", Status: st, Detail: d, Lab: tr.LabID, Trace: tr})
	if st == oracle.Pass {
		rec.Verdict, rec.Method, rec.DeclaredLoss = domain.RecoveryRestoreTestedWithLoss, "restore", lost
		return rec
	}
	if anyFail {
		rec.Verdict = domain.RecoveryUnsafe
	} else {
		rec.Verdict = domain.RecoveryUnknown
	}
	return rec
}
