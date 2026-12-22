package rehearsal

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal/rehearsaltest"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// fakeEnv builds the warehouse rehearsal environment on the in-memory lab runtime (no container
// engine). edit may change the copied example first.
func fakeEnv(t *testing.T, rt *rehearsaltest.Runtime, edit func(dir string)) *Env {
	t.Helper()
	dir := rehearsaltest.WarehouseDir(t, edit)
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	inv, err := inventory.Build(reg, spec, inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	env, excluded, notes, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: rt, Images: rehearsaltest.Images(reg), LeaseSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	if len(excluded) != 0 || len(notes) != 0 {
		t.Fatalf("excluded %v notes %v", excluded, notes)
	}
	return env
}

func fctx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// RL-T-11, RL-T-12, RL-NFR-17: on the in-memory lab the model-best plan passes every invariant at
// every checkpoint, the PR order is observed unsafe at the contract step, and every lab is removed.
func TestFakeLabWarehouseRun(t *testing.T) {
	rt := &rehearsaltest.Runtime{}
	env := fakeEnv(t, rt, nil)
	var events []Event
	env.Emit = func(ev Event) { events = append(events, ev) }
	ctx := fctx(t)
	tr := env.Run(ctx, best, RunOptions{LabID: "fake-best", Snapshots: []int{0, 4}})
	if st := tr.Status(); st != oracle.Pass {
		for _, c := range tr.Checkpoints {
			t.Logf("cp %d %s: %+v", c.AfterSteps, c.Phase, c.Results)
		}
		t.Fatalf("best plan: %s infra=%q failure=%q unsupported=%v", st, tr.InfraError, tr.Failure, tr.Unsupported)
	}
	if tr.CompletedTo != len(best) || len(tr.Checkpoints) != len(best)+1 || len(tr.Snapshots) != 2 || len(tr.Backfills) == 0 {
		t.Fatalf("trace: completed %d checkpoints %d snapshots %d backfills %d", tr.CompletedTo, len(tr.Checkpoints), len(tr.Snapshots), len(tr.Backfills))
	}
	if p := []string{tr.Checkpoints[0].Phase, tr.Checkpoints[2].Phase, tr.Checkpoints[3].Phase, tr.Checkpoints[5].Phase}; p[0] != "baseline" || p[1] != "mixed" || p[2] != "transition" || p[3] != "final" {
		t.Fatalf("phases: %v", p)
	}
	if _, _, ok := tr.FirstFailure(); ok {
		t.Fatal("a passing run has no first failure")
	}
	if len(events) == 0 || events[len(events)-1].Kind != "lab.down" || rt.Open() != 0 {
		t.Fatalf("lab not removed: open %d last event %+v", rt.Open(), events[len(events)-1])
	}

	pr := env.Run(ctx, env.Spec.Candidates[0].Actions, RunOptions{LabID: "fake-pr", StopOnFail: true})
	if st := pr.Status(); st != oracle.Fail {
		t.Fatalf("pr-author order: %s infra=%q", st, pr.InfraError)
	}
	cp, r, ok := pr.FirstFailure()
	if !ok || cp.AfterSteps != 3 || r.Status != oracle.Fail {
		t.Fatalf("first failure after %d steps: %+v", cp.AfterSteps, r)
	}
	if pr.CompletedTo != 3 || len(pr.Checkpoints) != 4 {
		t.Fatalf("StopOnFail must stop after the failing checkpoint: completed %d checkpoints %d", pr.CompletedTo, len(pr.Checkpoints))
	}
}

// RL-FR-22, RL-FR-23, RL-NFR-17: the recovery ladder on the in-memory lab. Before the contract step a
// plain rollback is tested; after it the model refutes the rollback, the reverse migration is not a
// lossless reversal, and forward completion (main run passed) or a restore from the snapshot before
// the barrier with declared loss is the tested recovery.
func TestFakeLabRecoveryLadder(t *testing.T) {
	rt := &rehearsaltest.Runtime{}
	env := fakeEnv(t, rt, nil)
	ctx := fctx(t)
	main := env.Run(ctx, best, RunOptions{LabID: "fake-main"})
	if main.Status() != oracle.Pass {
		t.Fatalf("main run: %s", main.Status())
	}
	barrier := 4

	rec := env.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 2, ModelRollbackSafe: true, Main: main, LabPrefix: "fake-rb", FirstIrreversible: &barrier, AllowForward: true})
	if rec.Verdict != domain.RecoveryRollbackTested || rec.Method != "rollback" || len(rec.Trials) != 1 || rec.Trials[0].Status != oracle.Pass {
		t.Fatalf("recovery@2: %+v", rec)
	}

	fwd := env.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 5, ModelRollbackSafe: false, ModelDetail: "v1 reads status", Main: main, LabPrefix: "fake-fw", FirstIrreversible: &barrier, AllowForward: true})
	if fwd.Verdict != domain.RecoveryForwardTested || fwd.Method != "forward" {
		t.Fatalf("recovery@5 with forward: %+v", fwd)
	}
	if fwd.Trials[0].Method != "rollback" || fwd.Trials[0].Status != oracle.Fail || !strings.Contains(fwd.Trials[0].Detail, "v1 reads status") {
		t.Fatalf("refuted rollback trial: %+v", fwd.Trials[0])
	}

	rs := env.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 5, ModelRollbackSafe: false, Main: main, LabPrefix: "fake-rs", FirstIrreversible: &barrier})
	if rs.Verdict != domain.RecoveryRestoreTestedWithLoss || rs.Method != "restore" || len(rs.DeclaredLoss) == 0 {
		t.Fatalf("recovery@5 without forward: %+v", rs)
	}
	last := rs.Trials[len(rs.Trials)-1]
	if last.Method != "restore" || last.Trace == nil || len(last.Trace.Snapshots) != 1 || rt.Count("exec pg_restore") == 0 {
		t.Fatalf("restore trial: %+v ops %d", last, rt.Count("exec pg_restore"))
	}
	if rt.Open() != 0 {
		t.Fatalf("%d labs left open", rt.Open())
	}
}

// RL-FR-23: a lossless reverse migration (no data destroyed) followed by a rollback is a tested
// rollback when the model refutes the plain rollback.
func TestFakeLabReverseMigrations(t *testing.T) {
	rt := &rehearsaltest.Runtime{}
	env := fakeEnv(t, rt, func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, "migrations", "001_expand_down.sql"), []byte("ALTER TABLE orders ALTER COLUMN status DROP DEFAULT;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rehearsaltest.Replace(t, filepath.Join(dir, "rolloutlab.yaml"), "file: migrations/001_expand.sql, transactional: true}", "file: migrations/001_expand.sql, transactional: true, reversible: migrations/001_expand_down.sql}")
	})
	ctx := fctx(t)
	rec := env.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 2, ModelRollbackSafe: false, ModelDetail: "refuted", LabPrefix: "fake-rev"})
	if rec.Verdict != domain.RecoveryRollbackTested || rec.Method != "reverse-migrations" {
		t.Fatalf("recovery@2: %+v", rec)
	}
	if rt.Count("start api-old") < 3 {
		t.Fatalf("rollback did not start old replicas: %v", rt.Ops)
	}

	// The reverse script fails: an observed failure of the recovery, not a tested rollback; the restore
	// then recovers with declared loss (nothing was written after the snapshot at 0? the ledger decides).
	rt2 := &rehearsaltest.Runtime{FailSQL: "DROP DEFAULT"}
	env2 := fakeEnv(t, rt2, func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, "migrations", "001_expand_down.sql"), []byte("ALTER TABLE orders ALTER COLUMN status DROP DEFAULT;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rehearsaltest.Replace(t, filepath.Join(dir, "rolloutlab.yaml"), "file: migrations/001_expand.sql, transactional: true}", "file: migrations/001_expand.sql, transactional: true, reversible: migrations/001_expand_down.sql}")
	})
	rec2 := env2.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 2, ModelRollbackSafe: false, LabPrefix: "fake-rev2"})
	var rev *Trial
	for i := range rec2.Trials {
		if rec2.Trials[i].Method == "reverse" {
			rev = &rec2.Trials[i]
		}
	}
	if rev == nil || rev.Status != oracle.Fail || !strings.Contains(rev.Detail, "reverse expand_orders failed") {
		t.Fatalf("failing reverse trial: %+v", rec2)
	}
	if rec2.Verdict != domain.RecoveryRestoreTestedWithLoss {
		t.Fatalf("restore after a failed reverse: %+v", rec2)
	}
}

// RL-NFR-06, RL-NFR-17: a lab that cannot be provisioned yields INCONCLUSIVE traces and trials,
// never a tested result; the ladder ends UNKNOWN (no trial failed) and never UNSAFE.
func TestFakeLabUnavailable(t *testing.T) {
	rt := &rehearsaltest.Runtime{UpErr: errors.New("engine unavailable")}
	env := fakeEnv(t, rt, nil)
	ctx := fctx(t)
	tr := env.Run(ctx, best, RunOptions{LabID: "fake-down"})
	if tr.Status() != oracle.Inconclusive || !strings.Contains(tr.InfraError, "engine unavailable") || len(tr.Actions) != len(best) {
		t.Fatalf("trace: %+v", tr)
	}
	rec := env.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 2, ModelRollbackSafe: true, LabPrefix: "fake-down"})
	if rec.Verdict != domain.RecoveryUnknown {
		t.Fatalf("verdict %s", rec.Verdict)
	}
	for _, tr := range rec.Trials {
		if tr.Status != oracle.Inconclusive || !strings.HasPrefix(tr.Detail, "lab: ") {
			t.Fatalf("trial %+v", tr)
		}
	}
}

// RL-NFR-06: failures while opening a lab (database connection, baseline, flags, replica start) are
// infrastructure errors; the lab is still removed.
func TestFakeLabOpenFailures(t *testing.T) {
	ctx := fctx(t)
	for name, tc := range map[string]struct {
		rt   *rehearsaltest.Runtime
		want string
		prep func(*Env)
	}{
		"connect":  {rt: &rehearsaltest.Runtime{ConnectErr: errors.New("connection refused")}, want: "connection refused"},
		"baseline": {rt: &rehearsaltest.Runtime{FailSQL: "CREATE TABLE orders"}, want: "baseline schema"},
		"fixture":  {rt: &rehearsaltest.Runtime{FailSQL: "INSERT INTO"}, want: "fixture"},
		"flags":    {rt: &rehearsaltest.Runtime{FailSQL: "rolloutlab_flags"}, want: "rolloutlab_flags"},
		"replica":  {rt: &rehearsaltest.Runtime{StartErr: map[string]error{"api-old": errors.New("image missing")}}, want: "image missing"},
	} {
		t.Run(name, func(t *testing.T) {
			env := fakeEnv(t, tc.rt, nil)
			if tc.prep != nil {
				tc.prep(env)
			}
			tr := env.Run(ctx, best, RunOptions{LabID: "fake-open-" + name})
			if tr.Status() != oracle.Inconclusive || !strings.Contains(tr.InfraError, tc.want) {
				t.Fatalf("infra %q status %s", tr.InfraError, tr.Status())
			}
			if tc.rt.Count("down ") != 1 || tc.rt.Open() != 0 {
				t.Fatalf("lab not removed: %v", tc.rt.Ops)
			}
		})
	}
}

// RL-FR-12, RL-NFR-06: a failing approved step is an observed FAIL (with a window after it), a runtime
// error while applying a step is INFRA, an action outside the catalog is never executed.
func TestFakeLabStepOutcomes(t *testing.T) {
	ctx := fctx(t)
	rt := &rehearsaltest.Runtime{FailSQL: "ADD COLUMN shipping_status"}
	env := fakeEnv(t, rt, nil)
	tr := env.Run(ctx, best, RunOptions{LabID: "fake-stepfail"})
	if tr.Status() != oracle.Fail || !strings.HasPrefix(tr.Failure, "step 1 migrate:expand_orders: migration expand_orders failed") || tr.CompletedTo != 0 || len(tr.Checkpoints) != 2 {
		t.Fatalf("step failure: status %s failure %q completed %d checkpoints %d", tr.Status(), tr.Failure, tr.CompletedTo, len(tr.Checkpoints))
	}

	rt2 := &rehearsaltest.Runtime{StartErr: map[string]error{"api-new": errors.New("no capacity")}}
	tr2 := fakeEnv(t, rt2, nil).Run(ctx, best, RunOptions{LabID: "fake-infra"})
	if tr2.Status() != oracle.Inconclusive || !strings.Contains(tr2.InfraError, "step 2 deploy:api: no capacity") || tr2.Failure != "" {
		t.Fatalf("infra: %q %q", tr2.InfraError, tr2.Failure)
	}

	rt3 := &rehearsaltest.Runtime{StopErr: errors.New("stop timeout")}
	tr3 := fakeEnv(t, rt3, nil).Run(ctx, best, RunOptions{LabID: "fake-stop"})
	if !strings.Contains(tr3.InfraError, "stop timeout") {
		t.Fatalf("stop: %q", tr3.InfraError)
	}

	env4 := fakeEnv(t, &rehearsaltest.Runtime{}, nil)
	for _, a := range []string{"shell:rm -rf /", "nocolon", "deploy:nope", "migrate:nope", "rollback:api"} {
		tr := env4.Run(ctx, []string{a}, RunOptions{LabID: "fake-cat"})
		switch a {
		case "rollback:api":
			// Nothing new is running: a rollback is a no-op step, the run completes.
			if tr.CompletedTo != 1 || tr.InfraError != "" {
				t.Fatalf("%s: %+v", a, tr)
			}
		default:
			if tr.InfraError == "" || tr.CompletedTo != 0 || tr.Status() != oracle.Inconclusive {
				t.Fatalf("%s must not run: infra %q completed %d", a, tr.InfraError, tr.CompletedTo)
			}
		}
	}
}

// RL-FR-16, RL-FR-17: flag toggles are applied to the lab flag table; drain and invalidate on a lab
// without broker or cache are UNSUPPORTED, so the run is never PASS.
func TestFakeLabFlagsAndChannels(t *testing.T) {
	ctx := fctx(t)
	rt := &rehearsaltest.Runtime{}
	env := fakeEnv(t, rt, nil)
	env.Spec.Flags = []releases.FlagSpec{{Name: "new-checkout", Initial: false}}
	var toggled []Event
	env.Emit = func(ev Event) {
		if ev.Kind == "flag.toggled" {
			toggled = append(toggled, ev)
		}
	}
	tr := env.Run(ctx, []string{"flag:new-checkout=on", "flag:new-checkout=off"}, RunOptions{LabID: "fake-flags"})
	if tr.CompletedTo != 2 || len(toggled) != 2 || !strings.Contains(toggled[0].Detail, "new-checkout=true") || !strings.Contains(toggled[1].Detail, "new-checkout=false") {
		t.Fatalf("flags: completed %d events %+v infra %q", tr.CompletedTo, toggled, tr.InfraError)
	}
	tr = env.Run(ctx, []string{"drain:orders", "invalidate:orders"}, RunOptions{LabID: "fake-ch"})
	if tr.Status() != oracle.Inconclusive || len(tr.Unsupported) != 2 || !strings.Contains(tr.Unsupported[0], "no RabbitMQ or Kafka broker") || !strings.Contains(tr.Unsupported[1], "no Redis-protocol or Memcached cache") {
		t.Fatalf("channels: %s %v", tr.Status(), tr.Unsupported)
	}
}

// RL-NFR-06: snapshot failures and cancellation end the run as infrastructure errors; a failing
// lab removal is reported as an event.
func TestFakeLabSnapshotCancelCleanup(t *testing.T) {
	ctx := fctx(t)
	for name, rt := range map[string]*rehearsaltest.Runtime{
		"exit": {DumpExit: 1},
		"exec": {ExecErr: errors.New("exec refused")},
	} {
		for _, at := range []int{0, 2} {
			tr := fakeEnv(t, rt, nil).Run(ctx, best, RunOptions{LabID: "fake-snap", Snapshots: []int{at}})
			if tr.InfraError == "" || tr.CompletedTo != at {
				t.Fatalf("%s snapshot at %d: infra %q completed %d", name, at, tr.InfraError, tr.CompletedTo)
			}
		}
	}

	cctx, cancel := context.WithCancel(ctx)
	env := fakeEnv(t, &rehearsaltest.Runtime{}, nil)
	env.Emit = func(ev Event) {
		if ev.Kind == "checkpoint" && ev.Step == 1 {
			cancel()
		}
	}
	tr := env.Run(cctx, best, RunOptions{LabID: "fake-cancel"})
	if tr.InfraError != context.Canceled.Error() || tr.CompletedTo != 1 {
		t.Fatalf("cancel: infra %q completed %d", tr.InfraError, tr.CompletedTo)
	}

	rt := &rehearsaltest.Runtime{DownErr: errors.New("network busy")}
	env = fakeEnv(t, rt, nil)
	var kinds []string
	env.Emit = func(ev Event) { kinds = append(kinds, ev.Kind) }
	env.Run(ctx, []string{"migrate:expand_orders"}, RunOptions{LabID: "fake-cleanup"})
	if kinds[len(kinds)-1] != "lab.cleanup-error" {
		t.Fatalf("events %v", kinds)
	}
}

// RL-FR-19: a crash fault kills one replica at its step boundary and replaces it; a crash the
// runtime could not inject leaves the fault untested (UNSUPPORTED), never PASS.
func TestFakeLabCrashFault(t *testing.T) {
	ctx := fctx(t)
	crash := func(dir string) {
		p := filepath.Join(dir, "workloads", "warehouse-flow-v1.yaml")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, append(b, []byte("faults:\n  - {id: crash-api, kind: crash, target: api, atStep: 2}\n")...), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rt := &rehearsaltest.Runtime{}
	tr := fakeEnv(t, rt, crash).Run(ctx, best, RunOptions{LabID: "fake-crash"})
	if tr.Status() != oracle.Pass || rt.Count("kill ") != 1 {
		t.Fatalf("crash: %s unsupported %v kills %d", tr.Status(), tr.Unsupported, rt.Count("kill "))
	}
	rt2 := &rehearsaltest.Runtime{KillErr: errors.New("kill refused")}
	tr2 := fakeEnv(t, rt2, crash).Run(ctx, best, RunOptions{LabID: "fake-crash2"})
	if tr2.Status() != oracle.Inconclusive || len(tr2.Unsupported) != 1 || !strings.Contains(tr2.Unsupported[0], "crash-api") {
		t.Fatalf("uninjected crash: %s %v", tr2.Status(), tr2.Unsupported)
	}
}

// RL-FR-23: a replica that never becomes healthy is an observed failure of the revision, reported
// with the replica logs; at a deploy step of the main run it ends the run as INFRA (not a step
// failure), in a recovery trial it is a FAIL of that method.
func TestFakeLabUnhealthyReplica(t *testing.T) {
	old := healthTimeout
	healthTimeout = 600 * time.Millisecond
	t.Cleanup(func() { healthTimeout = old })
	ctx := fctx(t)
	rt := &rehearsaltest.Runtime{Unhealthy: map[string]bool{"api-new": true}}
	tr := fakeEnv(t, rt, nil).Run(ctx, best, RunOptions{LabID: "fake-unhealthy"})
	if !strings.Contains(tr.InfraError, "did not become healthy at /healthz: fake replica log") {
		t.Fatalf("unhealthy: %q", tr.InfraError)
	}

	// Rollback trial: the old replicas started by the rollback never become healthy.
	rt2 := &rehearsaltest.Runtime{Unhealthy: map[string]bool{}}
	env := fakeEnv(t, rt2, nil)
	env.Emit = func(ev Event) {
		if ev.Kind == "checkpoint" && ev.Step == 2 {
			rt2.Unhealthy["api-old"] = true
		}
	}
	rec := env.TestRecovery(ctx, RecoveryInput{Actions: best, AfterSteps: 2, ModelRollbackSafe: true, LabPrefix: "fake-uh"})
	if rec.Trials[0].Method != "rollback" || rec.Trials[0].Status != oracle.Fail || rec.Verdict != domain.RecoveryUnsafe {
		t.Fatalf("unhealthy rollback: %+v", rec)
	}
}

// RL-NFR-17: the database connector of a runtime is found behind wrapping runtimes; container
// runtimes have none.
func TestDBConnectorBehindWrappers(t *testing.T) {
	rt := &rehearsaltest.Runtime{}
	if dbConnector(unwrapRuntime{unwrapRuntime{rt}}) != rt {
		t.Fatal("connector behind two wrappers not found")
	}
	if dbConnector(plainRuntime{}) != nil || dbConnector(unwrapRuntime{plainRuntime{}}) != nil || dbConnector(nil) != nil {
		t.Fatal("a runtime without a connector has none")
	}
	env := fakeEnv(t, rt, nil)
	env.Runtime = unwrapRuntime{rt}
	if tr := env.Run(fctx(t), []string{"migrate:expand_orders"}, RunOptions{LabID: "fake-wrapped"}); tr.CompletedTo != 1 || tr.InfraError != "" {
		t.Fatalf("wrapped runtime: %+v", tr)
	}
}

// RL-FR-11, RL-FR-16, RL-FR-21: NewEnv rejects an unknown workload, excludes missing, unapproved and
// AI-suggested invariants with the reason, notes runtime profiles the topology does not provide, and
// fails on unreadable database inputs.
func TestNewEnvInputs(t *testing.T) {
	dir := rehearsaltest.WarehouseDir(t, nil)
	load := func() (*releases.Registry, releases.ReleaseSpec, *inventory.Inventory) {
		reg, err := releases.LoadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		spec := reg.Releases["release.yaml"]
		inv, err := inventory.Build(reg, spec, inventory.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return reg, spec, inv
	}
	rt := &rehearsaltest.Runtime{}
	reg, spec, inv := load()
	in := EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: rt, Images: rehearsaltest.Images(reg), LeaseSeconds: 600}

	bad := in
	bad.Spec.WorkloadRef = "nope"
	if _, _, _, err := NewEnv(bad); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("unknown workload: %v", err)
	}

	x := in
	x.Spec.Invariants = append(append([]string(nil), spec.Invariants...), "missing-v1", "ai-suggested-unique-sku-v1")
	env, excluded, _, err := NewEnv(x)
	if err != nil {
		t.Fatal(err)
	}
	if len(excluded) != 2 || excluded[0].Reason != "not found in registry" || !strings.Contains(excluded[1].Reason, "AI-suggested") || len(env.Invariants) != len(spec.Invariants) {
		t.Fatalf("excluded %+v invariants %d", excluded, len(env.Invariants))
	}
	x.Approved = map[string]bool{"no-server-errors-v1": true, "ai-suggested-unique-sku-v1": true}
	env, excluded, _, err = NewEnv(x)
	if err != nil {
		t.Fatal(err)
	}
	if len(env.Invariants) != 2 || len(excluded) != len(spec.Invariants) {
		t.Fatalf("approved set: invariants %d excluded %+v", len(env.Invariants), excluded)
	}
	for _, e := range excluded[:len(excluded)-1] {
		if e.Reason != "not approved" {
			t.Fatalf("excluded %+v", excluded)
		}
	}

	for runtime, want := range map[string]string{
		"compose-pg-rabbitmq": "out-of-scope broker rabbitmq",
		"compose-pg-kafka":    "out-of-scope broker kafka",
		"compose-mysql":       "expects a mysql database but the topology database is postgres",
	} {
		y := in
		y.Spec.Runtime = runtime
		_, _, notes, err := NewEnv(y)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(notes, "\n"), want) {
			t.Fatalf("%s: notes %v", runtime, notes)
		}
	}

	for name, mut := range map[string]func(*releases.Registry){
		"baseline": func(r *releases.Registry) { r.Project.Database.Baseline = "db/missing.sql" },
		"profile":  func(r *releases.Registry) { r.Project.Database.FixtureProfile = "db/missing.yaml" },
		"parse":    func(r *releases.Registry) { r.Project.Database.FixtureProfile = "db/baseline.sql" },
	} {
		reg2, spec2, inv2 := load()
		db := *reg2.Project.Database
		reg2.Project.Database = &db
		mut(reg2)
		if _, _, _, err := NewEnv(EnvInput{Registry: reg2, Spec: spec2, Inventory: inv2, Runtime: rt, Images: rehearsaltest.Images(reg2), LeaseSeconds: 600}); err == nil {
			t.Fatalf("%s: no error", name)
		}
	}
	reg3, spec3, inv3 := load()
	reg3.Project.Database = nil
	env, _, _, err = NewEnv(EnvInput{Registry: reg3, Spec: spec3, Inventory: inv3, Runtime: rt, Images: rehearsaltest.Images(reg3), LeaseSeconds: 600})
	if err != nil || env.Baseline != "" || env.FixtureSQL != "" {
		t.Fatalf("no database inputs: %v", err)
	}
}

// RL-FR-21, RL-NFR-06: trace status never reports PASS for an infrastructure error, an UNSUPPORTED
// action without a failure, or a run without any evaluated invariant.
func TestTraceStatus(t *testing.T) {
	pass := oracle.Result{Invariant: "a", Status: oracle.Pass}
	fail := oracle.Result{Invariant: "a", Status: oracle.Fail}
	inc := oracle.Result{Invariant: "b", Status: oracle.Inconclusive}
	cp := func(rs ...oracle.Result) []Checkpoint { return []Checkpoint{{AfterSteps: 1, Results: rs}} }
	for name, tc := range map[string]struct {
		tr   Trace
		want oracle.Status
	}{
		"infra wins over fail":    {Trace{InfraError: "x", Checkpoints: cp(fail)}, oracle.Inconclusive},
		"step failure":            {Trace{Failure: "step 1", Checkpoints: cp(pass)}, oracle.Fail},
		"unsupported":             {Trace{Unsupported: []string{"u"}, Checkpoints: cp(pass)}, oracle.Inconclusive},
		"unsupported with a fail": {Trace{Unsupported: []string{"u"}, Checkpoints: cp(fail)}, oracle.Fail},
		"no results":              {Trace{}, oracle.Inconclusive},
		"inconclusive invariant":  {Trace{Checkpoints: cp(pass, inc)}, oracle.Inconclusive},
		"fail":                    {Trace{Checkpoints: cp(pass, fail)}, oracle.Fail},
		"pass":                    {Trace{Checkpoints: cp(pass)}, oracle.Pass},
	} {
		if got := tc.tr.Status(); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	tr := Trace{Checkpoints: []Checkpoint{{AfterSteps: 1, Results: []oracle.Result{pass}}, {AfterSteps: 2, Results: []oracle.Result{inc, fail}}}}
	if c, r, ok := tr.FirstFailure(); !ok || c.AfterSteps != 2 || r.Status != oracle.Fail {
		t.Fatalf("first failure: %v %+v", ok, c)
	}
}

// RL-FR-15, RL-FR-11: readiness of a gRPC replica is a grpc.health.v1 check of the instance's own
// address only; a replica that never answers ends the wait with the caller's context, never as
// healthy.
func TestWaitGRPCHealthyEndsWithContext(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	l := &lab.Lab{ID: "g", Manifest: lab.Manifest{Containers: []lab.ContainerDecl{{Name: "rpc-old", Role: "service", Service: "rpc", Version: "old", Port: port, Protocol: "grpc"}}}}
	s := &session{env: &Env{Runtime: &rehearsaltest.Runtime{}}, l: l, trace: &Trace{}}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	err = s.waitHealthy(ctx, &lab.Instance{Name: "g-rpc-old-0", Service: "rpc", Version: "old", Host: "127.0.0.1", Port: port})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v", err)
	}
}
