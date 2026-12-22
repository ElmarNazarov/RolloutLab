package rehearsal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal/rehearsaltest"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// execWrap changes the in-memory lab's database execs: an empty pg_dump or a failing pg_restore.
type execWrap struct {
	*rehearsaltest.Runtime
	emptyDump, failRestore bool
}

func (w *execWrap) Exec(ctx context.Context, l *lab.Lab, in *lab.Instance, argv []string, stdin []byte) (*lab.ExecResult, error) {
	switch {
	case w.emptyDump && len(argv) > 0 && argv[0] == "pg_dump":
		return &lab.ExecResult{}, nil
	case w.failRestore && len(argv) > 0 && argv[0] == "pg_restore":
		return &lab.ExecResult{ExitCode: 1, Stderr: []byte("pg_restore: error: could not execute query")}, nil
	}
	return w.Runtime.Exec(ctx, l, in, argv, stdin)
}

// stopAfter lets the in-memory lab stop ok replicas, then refuses.
type stopAfter struct {
	*rehearsaltest.Runtime
	mu    sync.Mutex
	ok, n int
}

func (s *stopAfter) StopReplica(ctx context.Context, l *lab.Lab, in *lab.Instance) error {
	s.mu.Lock()
	s.n++
	n := s.n
	s.mu.Unlock()
	if n > s.ok {
		return errors.New("stop refused")
	}
	return s.Runtime.StopReplica(ctx, l, in)
}

// healErr refuses to heal a partition.
type healErr struct{ *rehearsaltest.Runtime }

func (healErr) Heal(context.Context, *lab.Lab, *lab.Instance) error {
	return errors.New("heal refused")
}

func trialOf(t *testing.T, rec Recovery, method string) Trial {
	t.Helper()
	for _, tr := range rec.Trials {
		if tr.Method == method {
			return tr
		}
	}
	t.Fatalf("no %s trial in %+v", method, rec)
	return Trial{}
}

func appendWorkload(t *testing.T, text string) func(dir string) {
	return func(dir string) {
		p := filepath.Join(dir, "workloads", "warehouse-flow-v1.yaml")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, append(b, []byte(text)...), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// RL-FR-22, RL-NFR-06: when the prefix cannot be replayed in a trial lab no recovery is tested: every
// trial is INCONCLUSIVE and the verdict is UNKNOWN, never a tested recovery and never UNSAFE.
func TestFakeLabRecoveryPrefixNotReplayed(t *testing.T) {
	rt := &rehearsaltest.Runtime{FailSQL: "ADD COLUMN shipping_status"}
	env := fakeEnv(t, rt, nil)
	rec := env.TestRecovery(fctx(t), RecoveryInput{Actions: best, AfterSteps: 2, ModelRollbackSafe: true, LabPrefix: "fake-pfx"})
	if rec.Verdict != domain.RecoveryUnknown || len(rec.Trials) == 0 {
		t.Fatalf("verdict %s trials %+v", rec.Verdict, rec.Trials)
	}
	for _, tr := range rec.Trials {
		if tr.Status != oracle.Inconclusive || !strings.HasPrefix(tr.Detail, "prefix replay did not complete") {
			t.Fatalf("trial %s: %s %q", tr.Method, tr.Status, tr.Detail)
		}
	}
	if rt.Open() != 0 {
		t.Fatalf("%d labs left open", rt.Open())
	}
}

// RL-FR-22: before any deploy step nothing new runs, so the rollback trial is the old topology
// itself and the rollback is tested.
func TestFakeLabRollbackBeforeDeploy(t *testing.T) {
	rt := &rehearsaltest.Runtime{}
	rec := fakeEnv(t, rt, nil).TestRecovery(fctx(t), RecoveryInput{Actions: best, AfterSteps: 1, ModelRollbackSafe: true, LabPrefix: "fake-rb1"})
	if rec.Verdict != domain.RecoveryRollbackTested || rec.Method != "rollback" || len(rec.Trials) != 1 || rt.Count("stop ") != 0 {
		t.Fatalf("rollback@1: %+v stops %d", rec, rt.Count("stop "))
	}
}

// RL-FR-23, RL-NFR-06: a restore trial that the lab cannot carry out (no snapshot taken, pg_restore
// failing, replicas that cannot be stopped or restarted) is INCONCLUSIVE and never a
// RESTORE_TESTED_WITH_LOSS; with the rollback refuted by the model the checkpoint stays UNSAFE.
func TestFakeLabRestoreTrialNotCarriedOut(t *testing.T) {
	ctx := fctx(t)
	for name, tc := range map[string]struct {
		rt   func(*rehearsaltest.Runtime) lab.Runtime
		base *rehearsaltest.Runtime
		want string
	}{
		"no snapshot":     {rt: func(r *rehearsaltest.Runtime) lab.Runtime { return &execWrap{Runtime: r, emptyDump: true} }, base: &rehearsaltest.Runtime{}, want: "no snapshot at step 0"},
		"restore fails":   {rt: func(r *rehearsaltest.Runtime) lab.Runtime { return &execWrap{Runtime: r, failRestore: true} }, base: &rehearsaltest.Runtime{}, want: "could not execute query"},
		"stop refused":    {base: &rehearsaltest.Runtime{StopErr: errors.New("stop refused")}, want: "stop refused"},
		"restart refused": {base: &rehearsaltest.Runtime{StartErr: map[string]error{"api-old": errors.New("image missing")}, StartOK: map[string]int{"api-old": 2}}, want: "image missing"},
	} {
		t.Run(name, func(t *testing.T) {
			env := fakeEnv(t, tc.base, nil)
			if tc.rt != nil {
				env.Runtime = tc.rt(tc.base)
			}
			rec := env.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 1, ModelRollbackSafe: false, ModelDetail: "refuted", LabPrefix: "fake-rsx"})
			rs := trialOf(t, rec, "restore")
			if rs.Status != oracle.Inconclusive || !strings.HasPrefix(rs.Detail, "recovery action not completed: ") || !strings.Contains(rs.Detail, tc.want) {
				t.Fatalf("restore trial: %s %q", rs.Status, rs.Detail)
			}
			if rs.Trace == nil || rs.Trace.InfraError == "" || rs.Trace.Status() != oracle.Inconclusive {
				t.Fatalf("restore trace must carry the infrastructure error: %+v", rs.Trace)
			}
			if rec.Verdict != domain.RecoveryUnsafe || len(rec.DeclaredLoss) != 0 {
				t.Fatalf("verdict %s loss %v", rec.Verdict, rec.DeclaredLoss)
			}
			if tc.base.Open() != 0 {
				t.Fatalf("%d labs left open", tc.base.Open())
			}
		})
	}
}

// RL-FR-23: a reverse script that cannot be read is never run as a reversal: the reverse trial is
// INCONCLUSIVE with the reason, and the ladder goes on to the restore.
func TestFakeLabUnreadableReverseScript(t *testing.T) {
	env := fakeEnv(t, &rehearsaltest.Runtime{}, nil)
	r := env.Registry.Recipes["migration-01"]
	r.Reversible = "migrations/001_missing_down.sql"
	env.Registry.Recipes["migration-01"] = r
	if _, err := env.reversalLoss([]string{"migrate:expand_orders"}); err == nil {
		t.Fatal("reversal loss of an unreadable reverse script")
	}
	if _, err := env.reversalLoss([]string{"deploy:api", "migrate:nope"}); err == nil {
		t.Fatal("reversal loss of an unknown migration")
	}
	rec := env.TestRecovery(fctx(t), RecoveryInput{Actions: best, AfterSteps: 1, ModelRollbackSafe: false, ModelDetail: "refuted", LabPrefix: "fake-unr"})
	rev := trialOf(t, rec, "reverse")
	if rev.Status != oracle.Inconclusive || rev.Trace != nil || !strings.Contains(rev.Detail, "not a lossless reversal") || !strings.Contains(rev.Detail, "001_missing_down.sql") {
		t.Fatalf("reverse trial: %+v", rev)
	}
	if rec.Verdict != domain.RecoveryRestoreTestedWithLoss || rec.Method != "restore" {
		t.Fatalf("ladder after the unreadable reverse: %s %s", rec.Verdict, rec.Method)
	}
}

// RL-FR-23, RL-NFR-06: a reverse trial whose rollback the lab cannot carry out is INCONCLUSIVE, not
// a tested or failed reversal.
func TestFakeLabReverseTrialRollbackRefused(t *testing.T) {
	base := &rehearsaltest.Runtime{}
	env := fakeEnv(t, base, func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, "migrations", "001_expand_down.sql"), []byte("ALTER TABLE orders ALTER COLUMN status DROP DEFAULT;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rehearsaltest.Replace(t, filepath.Join(dir, "rolloutlab.yaml"), "file: migrations/001_expand.sql, transactional: true}", "file: migrations/001_expand.sql, transactional: true, reversible: migrations/001_expand_down.sql}")
	})
	env.Runtime = &stopAfter{Runtime: base, ok: 1}
	rec := env.TestRecovery(fctx(t), RecoveryInput{Actions: best, AfterSteps: 2, ModelRollbackSafe: false, ModelDetail: "refuted", LabPrefix: "fake-revrb"})
	rev := trialOf(t, rec, "reverse")
	if rev.Status != oracle.Inconclusive || !strings.Contains(rev.Detail, "recovery action not completed: stop refused") {
		t.Fatalf("reverse trial: %s %q", rev.Status, rev.Detail)
	}
	if rec.Verdict == domain.RecoveryRollbackTested || rec.Verdict == domain.RecoveryRestoreTestedWithLoss {
		t.Fatalf("verdict %s", rec.Verdict)
	}
}

// RL-FR-22: forward completion counts only when the main run passed; a completed main run that is
// not PASS (here UNSUPPORTED) is an INCONCLUSIVE forward trial and the ladder goes on to the restore.
func TestForwardRequiresPassingMainRun(t *testing.T) {
	env := fakeEnv(t, &rehearsaltest.Runtime{}, nil)
	main := &Trace{LabID: "main", CompletedTo: len(best), Unsupported: []string{"fault f1 was declared but never injected"},
		Checkpoints: []Checkpoint{{AfterSteps: 5, Results: []oracle.Result{{Invariant: "a", Status: oracle.Pass}}}}}
	rec := env.TestRecovery(fctx(t), RecoveryInput{Actions: best, AfterSteps: 1, ModelRollbackSafe: false, ModelDetail: "refuted", Main: main, AllowForward: true, LabPrefix: "fake-fwd"})
	fw := trialOf(t, rec, "forward")
	if fw.Status != oracle.Inconclusive || fw.Lab != "main" {
		t.Fatalf("forward trial %+v", fw)
	}
	if rec.Verdict == domain.RecoveryForwardTested || rec.Method == "forward" {
		t.Fatalf("forward claimed from a non-passing main run: %+v", rec)
	}
}

// RL-FR-19, RL-NFR-06: a partitioned target that cannot be healed leaves the lab unusable: the run
// ends as an infrastructure error after the step's window, never as PASS.
func TestFakeLabHealFailureIsInfra(t *testing.T) {
	base := &rehearsaltest.Runtime{}
	env := fakeEnv(t, base, appendWorkload(t, "faults:\n  - {id: cut-api, kind: timeout, target: api, atStep: 1, durationMs: 10}\n"))
	env.Runtime = healErr{base}
	tr := env.Run(fctx(t), best, RunOptions{LabID: "fake-heal"})
	if tr.Status() != oracle.Inconclusive || tr.CompletedTo != 1 || !strings.HasPrefix(tr.InfraError, "step 1: fault cut-api: restoring") || !strings.Contains(tr.InfraError, "heal refused") {
		t.Fatalf("heal failure: %s completed %d infra %q", tr.Status(), tr.CompletedTo, tr.InfraError)
	}
	if base.Count("partition ") != 1 || base.Open() != 0 {
		t.Fatalf("ops %v open %d", base.Ops, base.Open())
	}
}

// RL-FR-19: a crash fault whose target has no replica is not injected, so a complete run reports it
// as UNSUPPORTED and does not pass.
func TestFakeLabCrashWithoutTarget(t *testing.T) {
	rt := &rehearsaltest.Runtime{}
	tr := fakeEnv(t, rt, appendWorkload(t, "faults:\n  - {id: crash-ghost, kind: crash, target: ghost, atStep: 1}\n")).Run(fctx(t), best, RunOptions{LabID: "fake-crash-ghost"})
	if tr.Status() != oracle.Inconclusive || rt.Count("kill ") != 0 || len(tr.Unsupported) != 1 || !strings.Contains(tr.Unsupported[0], "crash-ghost") {
		t.Fatalf("crash without target: %s kills %d unsupported %v", tr.Status(), rt.Count("kill "), tr.Unsupported)
	}
}

// RL-FR-16: a lab running a RabbitMQ broker gets its driver at open time and closes it with the lab;
// a broker that cannot declare the workload's event channels makes the lab unusable (INCONCLUSIVE).
func TestFakeLabWithBroker(t *testing.T) {
	ctx := fctx(t)
	base := &rehearsaltest.Runtime{}
	env := fakeEnv(t, base, nil)
	env.Runtime = &brokerLab{Runtime: base}
	tr := env.Run(ctx, []string{"migrate:expand_orders"}, RunOptions{LabID: "fake-mq"})
	if tr.InfraError != "" || tr.CompletedTo != 1 || len(eventsOf(tr, "events.settled")) != 0 {
		t.Fatalf("broker lab without event channels: %q %d", tr.InfraError, tr.CompletedTo)
	}
	env.Workload.Actors = append(env.Workload.Actors, releases.WorkloadActor{ID: "producer", Target: "api",
		Actions: []releases.WorkloadAction{{ID: "pub", Kind: "publish", Channel: "orders.events", EventClass: "OrderCreated.v1"}}})
	tr = env.Run(ctx, best, RunOptions{LabID: "fake-mq2"})
	if tr.Status() != oracle.Inconclusive || !strings.Contains(tr.InfraError, "event channel orders.events") || base.Open() != 0 {
		t.Fatalf("unreachable broker: %s %q open %d", tr.Status(), tr.InfraError, base.Open())
	}
}

// brokerLab adds a RabbitMQ container (nothing listens on its admin port) to every in-memory lab.
type brokerLab struct{ *rehearsaltest.Runtime }

func (b *brokerLab) Up(ctx context.Context, m lab.Manifest) (*lab.Lab, error) {
	l, err := b.Runtime.Up(ctx, m)
	if err != nil {
		return nil, err
	}
	l.Instances[m.LabID+"-rabbitmq"] = &lab.Instance{Name: m.LabID + "-rabbitmq", Role: "broker", Host: "127.0.0.1", Alias: "rabbitmq", Engine: lab.EngineRabbitMQ}
	return l, nil
}
