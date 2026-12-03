package rehearsal

import (
	"context"
	"fmt"
	"slices"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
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
		s.trace.Failure = err.Error()
		s.window(ctx, len(prefix), len(prefix), true, excluded)
		return s.trace, oracle.Fail, err.Error()
	}
	cp := s.window(ctx, len(prefix), len(prefix), true, excluded)
	// A recovery is judged on the recovery window only; final-phase invariants do not apply.
	st := oracle.Pass
	ran := false
	for _, r := range cp.Results {
		switch r.Status {
		case oracle.Fail:
			return s.trace, oracle.Fail, fmt.Sprintf("%s: %s", r.Invariant, r.Detail)
		case oracle.Inconclusive:
			if !r.Sparse {
				st = oracle.Inconclusive
			}
		case oracle.Pass:
			ran = true
		}
	}
	if !ran {
		st = oracle.Inconclusive
	}
	return s.trace, st, "recovery window evaluated"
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
		for _, svc := range e.services() {
			for _, in := range s.l.Replicas(svc, "") {
				_ = e.Runtime.StopReplica(ctx, s.l, in)
			}
		}
		if err := s.restore(ctx, dump); err != nil {
			return nil, err
		}
		for _, svc := range e.Inventory.Services {
			for i := 0; i < max(svc.OldReplicas, 1); i++ {
				if err := s.startReplica(ctx, svc.Name, "old"); err != nil {
					return nil, err
				}
			}
		}
		ex := map[string]bool{}
		for _, a := range s.ledger.Snapshot() {
			if a.Step > snapAt {
				ex[a.ID] = true
				lost = append(lost, fmt.Sprintf("%s (step %d, %s)", a.ID, a.Step, a.Action))
			}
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
