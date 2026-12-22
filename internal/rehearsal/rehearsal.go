// Package rehearsal executes a candidate plan step by step in an isolated lab with traffic, faults
// and oracle checkpoints (RL-FR-12, RL-FR-13, RL-FR-14, RL-FR-20), and runs recovery trials at checkpoints (RL-FR-22, RL-FR-23).
// Only approved actions from the IR action catalog are executed; there is no path that runs text
// produced by a model or found in an imported bundle.
package rehearsal

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/backfill"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// Env is everything needed to provision and drive labs for one release.
type Env struct {
	Runtime    lab.Runtime
	Registry   *releases.Registry
	Spec       releases.ReleaseSpec
	Inventory  *inventory.Inventory
	Manifest   lab.Manifest // template; LabID is replaced per lab
	Workload   *releases.Workload
	Invariants []releases.Invariant
	Baseline   string
	FixtureSQL string
	Seed       int64
	// Emit receives progress events (persisted by the campaign engine).
	Emit func(Event)
	// DSN overrides the lab database address (tests); default is the lab's own database container.
	DSN string
	// Images maps release image names to immutable digest references (runner images, RL-FR-13).
	Images map[string]string
	// Corpora are the old-format event corpora named by approved contracts, by file (RL-FR-16).
	Corpora map[string][]map[string]any
}

type Event struct {
	At         time.Time `json:"at"`
	Lab        string    `json:"lab"`
	Kind       string    `json:"kind"`
	Step       int       `json:"step"`
	Action     string    `json:"action,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	DurationMs int64     `json:"durationMs,omitempty"`
}

type Checkpoint struct {
	AfterSteps int                 `json:"afterSteps"`
	Phase      string              `json:"phase"`
	Active     map[string][]string `json:"active"`
	Ready      map[string]int      `json:"ready"`
	Actions    int                 `json:"actions"`
	Results    []oracle.Result     `json:"results"`
}

// Trace is the evidence of one lab run.
type Trace struct {
	LabID       string             `json:"labId"`
	Actions     []string           `json:"actions"`
	Events      []Event            `json:"events"`
	Checkpoints []Checkpoint       `json:"checkpoints"`
	Outcomes    []workload.Outcome `json:"outcomes"`
	Ledger      []workload.Ack     `json:"ledger"`
	Backfills   []backfill.Report  `json:"backfills,omitempty"`
	Snapshots   map[int][]byte     `json:"-"`
	SnapshotAt  map[int]time.Time  `json:"snapshotAt,omitempty"`
	Failure     string             `json:"failure,omitempty"`
	InfraError  string             `json:"infraError,omitempty"`
	Unsupported []string           `json:"unsupported,omitempty"`
	CompletedTo int                `json:"completedTo"`
}

// Status of a trace: FAIL if any checkpoint failed, INCONCLUSIVE if anything was not evaluable.
func (t *Trace) Status() oracle.Status {
	if t.InfraError != "" {
		return oracle.Inconclusive
	}
	var all []oracle.Result
	for _, c := range t.Checkpoints {
		all = append(all, c.Results...)
	}
	if t.Failure != "" {
		return oracle.Fail
	}
	if len(t.Unsupported) > 0 {
		if oracle.Aggregate(all) == oracle.Fail {
			return oracle.Fail
		}
		return oracle.Inconclusive
	}
	// Each invariant must have passed at least once and never failed.
	by := map[string][]oracle.Result{}
	for _, r := range all {
		by[r.Invariant] = append(by[r.Invariant], r)
	}
	st := oracle.Pass
	for _, rs := range by {
		switch oracle.AggregateWindows(rs) {
		case oracle.Fail:
			return oracle.Fail
		case oracle.Inconclusive:
			st = oracle.Inconclusive
		}
	}
	if len(by) == 0 {
		return oracle.Inconclusive
	}
	return st
}

// FirstFailure returns the earliest failing checkpoint result, if any.
func (t *Trace) FirstFailure() (Checkpoint, oracle.Result, bool) {
	for _, c := range t.Checkpoints {
		for _, r := range c.Results {
			if r.Status == oracle.Fail {
				return c, r, true
			}
		}
	}
	return Checkpoint{}, oracle.Result{}, false
}

// session is one provisioned lab.
type session struct {
	env     *Env
	l       *lab.Lab
	db      labdb.Conn
	trace   *Trace
	ledger  *workload.Ledger
	runner  *workload.Runner
	mu      sync.Mutex
	nextIdx map[string]int
	flags   map[string]bool
	// recoveryRound varies the seed of extended recovery windows (see Env.trial).
	recoveryRound int
	// broker and cache drive the lab's event broker (RabbitMQ or Kafka) and cache (Redis-protocol
	// or Memcached); nil when absent.
	broker lab.EventBroker
	cache  lab.CacheEngine
	events eventModel
	// topo is the channel topology of the approved contracts; replayed are the corpus files already
	// replayed; partitions are the per-partition depths of the last settle (RL-FR-16, RL-FR-17).
	topo       channelTopology
	replayed   map[string]bool
	partitions map[string][]int
	// produced are the event classes with an active producer in the previous window.
	produced map[string]bool
	// injected are the ids of the workload faults injected so far.
	injected map[string]bool
	// manifests are the MySQL snapshot manifests by dump digest (atomic restore, RL-FR-13).
	manifests map[string]labdb.MySQLManifest
}

func (e *Env) emit(t *Trace, ev Event) {
	ev.At = domain.Now()
	ev.Lab = t.LabID
	t.Events = append(t.Events, ev)
	if e.Emit != nil {
		e.Emit(ev)
	}
}

func (e *Env) service(name string) *inventory.Service {
	for i := range e.Inventory.Services {
		if e.Inventory.Services[i].Name == name {
			return &e.Inventory.Services[i]
		}
	}
	return nil
}

func (s *session) targets(svc, ver string) []workload.Target {
	var out []workload.Target
	for _, in := range s.l.Replicas(svc, ver) {
		// A replica fronted by a delay proxy is driven through it, so the driver's requests see the
		// latency of a delay fault too (RL-FR-19).
		host := in.Host
		if in.Proxy != nil {
			host = in.Proxy.Host
		}
		out = append(out, workload.Target{Service: svc, Version: in.Version, Replica: in.Alias, BaseURL: fmt.Sprintf("http://%s:%d", host, in.Port)})
	}
	return out
}

// open provisions a lab, loads baseline + fixture and starts the old revision.
func (e *Env) open(ctx context.Context, labID string) (*session, error) {
	m := e.Manifest
	// Every lab gets an ID of its own, so a retried campaign attempt never shares a lab ID with a
	// stale attempt's lab or a leftover the reaper is removing (RL-NFR-10, RL-FR-34).
	labID = lab.UniqueLabID(labID)
	m.LabID = labID
	t := &Trace{LabID: labID, Snapshots: map[int][]byte{}, SnapshotAt: map[int]time.Time{}}
	s := &session{env: e, trace: t, ledger: &workload.Ledger{}, nextIdx: map[string]int{}, flags: map[string]bool{}}
	start := time.Now()
	l, err := e.Runtime.Up(ctx, m)
	if err != nil {
		return nil, err
	}
	s.l = l
	if err := s.connectChannels(); err != nil {
		s.close(ctx)
		return nil, err
	}
	e.emit(t, Event{Kind: "lab.up", Detail: fmt.Sprintf("%d infrastructure containers", len(l.Instances)), DurationMs: time.Since(start).Milliseconds()})
	if s.db, err = s.connect(ctx); err != nil {
		s.close(ctx)
		return nil, err
	}
	if e.Baseline != "" {
		if err := s.db.Exec(ctx, e.Baseline); err != nil {
			s.close(ctx)
			return nil, domain.Wrap(domain.CodeInvalidInput, err, "baseline schema")
		}
	}
	if e.FixtureSQL != "" {
		if err := s.execGenerated(ctx, e.FixtureSQL); err != nil {
			s.close(ctx)
			return nil, domain.Wrap(domain.CodeInvalidInput, err, "fixture")
		}
	}
	if err := labdb.EnsureFlagsTable(ctx, s.db); err != nil {
		s.close(ctx)
		return nil, err
	}
	for _, f := range e.Spec.Flags {
		if err := labdb.SetFlag(ctx, s.db, f.Name, f.Initial); err != nil {
			s.close(ctx)
			return nil, err
		}
		s.flags[f.Name] = f.Initial
		if err := s.mirrorFlag(ctx, f.Name, f.Initial); err != nil {
			s.close(ctx)
			return nil, err
		}
	}
	if err := s.seedCache(ctx); err != nil {
		s.close(ctx)
		return nil, err
	}
	for _, svc := range e.Inventory.Services {
		for i := 0; i < max(svc.OldReplicas, 1); i++ {
			if err := s.startReplica(ctx, svc.Name, "old"); err != nil {
				s.close(ctx)
				return nil, err
			}
		}
	}
	if err := s.ensureChannels(ctx); err != nil {
		s.close(ctx)
		return nil, err
	}
	s.runner = workload.NewRunner(e.Workload, s.targets, s.ledger)
	s.runner.GRPC = grpcCallers(e.Registry, e.Inventory)
	s.runner.Codec = s.topo.codecs
	if s.broker != nil {
		s.runner.Publisher = s.broker
	}
	e.emit(t, Event{Kind: "lab.ready", Detail: "baseline, fixture and old revision running", DurationMs: time.Since(start).Milliseconds()})
	return s, nil
}

func (s *session) close(ctx context.Context) {
	if s.db != nil {
		s.db.Close()
	}
	if s.broker != nil {
		s.broker.Close()
	}
	if s.l != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
		defer cancel()
		s.checkLost(cctx)
		if err := s.env.Runtime.Down(cctx, s.l); err != nil {
			s.env.emit(s.trace, Event{Kind: "lab.cleanup-error", Detail: err.Error()})
		} else {
			s.env.emit(s.trace, Event{Kind: "lab.down"})
		}
	}
}

// checkLost records an infrastructure error when the lab lost members to the infrastructure (a lost
// Kubernetes lab node, RL-T-29): what the trace observed after that is not evidence about the
// release, so a failure becomes INFRA_ERROR and never a finding or a pass. A trace that did not pass
// waits for the evidence (lab.LostChecker).
// An infrastructure error already recorded keeps its text and gets the loss appended, so the trace
// names the lost members whichever step noticed first.
func (s *session) checkLost(ctx context.Context) {
	if s.trace == nil {
		return
	}
	err := lab.LabLost(ctx, s.env.Runtime, s.l, s.trace.Status() != oracle.Pass)
	if err == nil {
		return
	}
	if s.trace.InfraError == "" {
		s.trace.InfraError = "lab infrastructure lost: " + err.Error()
	} else {
		s.trace.InfraError += "; lab infrastructure lost: " + err.Error()
	}
	s.env.emit(s.trace, Event{Kind: "lab.lost", Detail: err.Error()})
}

func (s *session) decl(svc, ver string) string { return svc + "-" + ver }

func (s *session) startReplica(ctx context.Context, svc, ver string) error {
	key := svc + "@" + ver
	s.mu.Lock()
	idx := s.nextIdx[key]
	s.nextIdx[key]++
	s.mu.Unlock()
	in, err := s.env.Runtime.StartReplica(ctx, s.l, s.decl(svc, ver), idx)
	if err != nil {
		return err
	}
	return s.waitHealthy(ctx, in)
}

// healthURL builds the probe URL for a lab instance. The path comes from the repository (label or
// readinessProbe), so it is validated and the URL is assembled structurally: the probe can never
// target a host other than the instance (RL-FR-11, SD-05).
func healthURL(host string, port int, path string) (string, error) {
	if path == "" {
		path = "/"
	}
	if !inventory.ValidHealthPath(path) {
		return "", domain.E(domain.CodeInvalidInput, "health path %q is not an absolute path on the instance", path)
	}
	// The manifest path is URL text (percent-encoding allowed): parse it as such instead of
	// putting it in url.URL.Path, which String() would escape a second time ("%20" -> "%2520").
	authority := net.JoinHostPort(host, strconv.Itoa(port))
	u, err := url.Parse("http://" + authority + path)
	if err != nil || u.Host != authority || u.Hostname() != host || u.User != nil || u.Fragment != "" {
		return "", domain.E(domain.CodeInvalidInput, "health URL does not target %s", host)
	}
	return u.String(), nil
}

// unhealthyError marks a replica that was started but never became healthy: an observed failure of
// the revision under test, unlike runtime errors (RL-FR-23).
type unhealthyError struct{ err error }

func (e *unhealthyError) Error() string { return e.err.Error() }
func (e *unhealthyError) Unwrap() error { return e.err }

// healthTimeout bounds the wait for a started replica to become healthy.
var healthTimeout = 90 * time.Second

func (s *session) waitHealthy(ctx context.Context, in *lab.Instance) error {
	d, _ := s.l.Decl(s.decl(in.Service, in.Version))
	if d.Protocol == "grpc" {
		return s.waitGRPCHealthy(ctx, in)
	}
	path := d.Health
	probe, err := healthURL(in.Host, in.Port, path)
	if err != nil {
		return err
	}
	hosts := &workload.LabHosts{}
	hosts.Allow(net.JoinHostPort(in.Host, strconv.Itoa(in.Port)))
	c := workload.NewLabClient(2*time.Second, hosts)
	deadline := time.Now().Add(healthTimeout)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, probe, nil)
		if resp, err := c.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode < 300 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	logs, _ := s.env.Runtime.Logs(ctx, s.l, in)
	return &unhealthyError{domain.E(domain.CodeInconclusive, "%s did not become healthy at %s: %s", in.Name, path, tailStr(logs, 400))}
}

func tailStr(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func (s *session) active() (map[string][]string, map[string]int) {
	act := map[string][]string{}
	ready := map[string]int{}
	for _, svc := range s.env.Inventory.Services {
		vs := map[string]bool{}
		for _, in := range s.l.Replicas(svc.Name, "") {
			vs[in.Version] = true
			ready[svc.Name]++
		}
		for v := range vs {
			act[svc.Name] = append(act[svc.Name], v)
		}
		sort.Strings(act[svc.Name])
	}
	return act, ready
}

// apply executes one approved action.
func (s *session) apply(ctx context.Context, step int, action string) error {
	kind, target, ok := strings.Cut(action, ":")
	if !ok {
		return domain.E(domain.CodeInvalidInput, "malformed action %q", action)
	}
	start := time.Now()
	defer func() {
		s.env.emit(s.trace, Event{Kind: "step.applied", Step: step, Action: action, DurationMs: time.Since(start).Milliseconds()})
	}()
	switch kind {
	case "deploy":
		svc := s.env.service(target)
		if svc == nil {
			return domain.E(domain.CodeInvalidInput, "unknown service %s", target)
		}
		olds := s.l.Replicas(target, "old")
		if len(olds) == 0 {
			return domain.E(domain.CodeInvalidInput, "%s: no old replicas left", target)
		}
		// start-first rolling step: surge one new replica, then retire one old replica.
		if err := s.startReplica(ctx, target, "new"); err != nil {
			return err
		}
		return s.env.Runtime.StopReplica(ctx, s.l, olds[len(olds)-1])
	case "rollback":
		news := s.l.Replicas(target, "new")
		for range news {
			if err := s.startReplica(ctx, target, "old"); err != nil {
				return err
			}
		}
		for _, in := range news {
			if err := s.env.Runtime.StopReplica(ctx, s.l, in); err != nil {
				return err
			}
		}
		return nil
	case "migrate":
		return s.migrate(ctx, target, 0)
	case "flag":
		name, val, _ := strings.Cut(target, "=")
		on := val != "off" && val != "false"
		if err := labdb.SetFlag(ctx, s.db, name, on); err != nil {
			return err
		}
		s.flags[name] = on
		if err := s.mirrorFlag(ctx, name, on); err != nil {
			return err
		}
		act, _ := s.active()
		s.env.emit(s.trace, Event{Kind: "flag.toggled", Step: step, Action: action, Detail: fmt.Sprintf("%s=%v while serving %v", name, on, act)})
		return nil
	case "drain":
		return s.drain(ctx, step, target)
	case "invalidate":
		return s.invalidate(ctx, step, target)
	}
	return domain.E(domain.CodeInvalidInput, "action kind %s is not in the approved catalog", kind)
}

func (s *session) recipe(migration string) (releases.RecipeDecl, error) {
	for _, m := range s.env.Spec.Migrations {
		if m.ID == migration {
			r, ok := s.env.Registry.Recipes[m.ApprovedRecipeRef]
			if !ok {
				return r, domain.E(domain.CodeInvalidInput, "recipe %s not found", m.ApprovedRecipeRef)
			}
			return r, nil
		}
	}
	return releases.RecipeDecl{}, domain.E(domain.CodeInvalidInput, "migration %s not in release", migration)
}

func (s *session) migrate(ctx context.Context, id string, failAfter int) error {
	r, err := s.recipe(id)
	if err != nil {
		return err
	}
	switch r.Kind {
	case "sql":
		f, err := s.env.Registry.ReadFile(r.File)
		if err != nil {
			return err
		}
		if err := s.execStep(ctx, string(f.Data), r.Transactional == nil || *r.Transactional); err != nil {
			return &stepFailure{fmt.Sprintf("migration %s failed: %v", id, err)}
		}
		return nil
	case lab.ToolAlembic, lab.ToolFlyway:
		return s.runTool(ctx, id, r, false)
	case "backfill":
		if r.Backfill == nil {
			return domain.E(domain.CodeInvalidInput, "recipe %s has no backfill", r.ID)
		}
		// The batched, resumable runner exists for PostgreSQL (pgx) and MySQL (the database's own
		// client); any other connection is UNSUPPORTED (RL-FR-13, RL-FR-14).
		var run func(backfill.Options) (*backfill.Report, error)
		switch db := s.db.(type) {
		case *labdb.DB:
			run = func(o backfill.Options) (*backfill.Report, error) { return backfill.Run(ctx, db.Pool, *r.Backfill, o) }
		case backfill.MySQLScripter:
			run = func(o backfill.Options) (*backfill.Report, error) { return backfill.RunMySQL(ctx, db, *r.Backfill, o) }
		default:
			msg := fmt.Sprintf("migrate:%s: backfill recipes are not run on a %s lab database", id, s.db.Dialect())
			s.trace.Unsupported = append(s.trace.Unsupported, msg)
			return domain.E(domain.CodeUnsupported, "%s", msg)
		}
		for _, f := range s.env.Workload.Faults {
			if faultKind(f.Kind) == "partialBackfill" && (f.Target == id || f.Target == r.ID) && failAfter == 0 {
				failAfter = max(f.AfterBatches, 1)
				s.markInjected(f.ID)
			}
		}
		rep, err := run(backfill.Options{RunID: id, FailAfterBatches: failAfter})
		if errors.Is(err, backfill.ErrInjected) {
			s.trace.Backfills = append(s.trace.Backfills, *rep)
			s.env.emit(s.trace, Event{Kind: "fault.injected", Action: "migrate:" + id, Detail: fmt.Sprintf("backfill interrupted after %d batches; resuming", rep.Batches)})
			rep, err = run(backfill.Options{RunID: id})
		}
		if rep != nil {
			s.trace.Backfills = append(s.trace.Backfills, *rep)
		}
		if err != nil {
			return &stepFailure{fmt.Sprintf("backfill %s failed: %v", id, err)}
		}
		return nil
	}
	if ad, ok := s.env.Registry.Adapted[r.ID]; ok {
		if err := s.execStep(ctx, ad.SQL, !ad.NonTransactional && (r.Transactional == nil || *r.Transactional)); err != nil {
			return &stepFailure{fmt.Sprintf("migration %s (%s) failed: %v", id, ad.Plugin, err)}
		}
		return nil
	}
	return domain.E(domain.CodeUnsupported, "recipe kind %s", r.Kind)
}

func (s *session) reverse(ctx context.Context, id string) (bool, error) {
	r, err := s.recipe(id)
	if err != nil {
		return false, err
	}
	var down string
	switch ad, ok := s.env.Registry.Adapted[r.ID]; {
	case r.Reversible != "":
		f, err := s.env.Registry.ReadFile(r.Reversible)
		if err != nil {
			return false, err
		}
		down = string(f.Data)
	case ok && ad.Rollback != "":
		down = ad.Rollback
	case r.Kind == lab.ToolAlembic:
		// downgrade() runs through the Alembic runner; an uninterpretable or empty downgrade is
		// no reverse step at all (RL-FR-22, RL-FR-23).
		if _, extra, ok, err := downView(s.env.Registry, r); err != nil || !ok || len(extra) > 0 {
			return false, err
		}
		return true, s.runTool(ctx, id, r, true)
	default:
		return false, nil
	}
	if r.Kind == lab.ToolFlyway {
		// A Flyway undo (U) or reverse script: the undone script also leaves the schema history,
		// in the same transaction on PostgreSQL, so a later forward step runs it again (RL-FR-13).
		forget, err := lab.FlywayForgetSQL(s.dbEngine(), r.File)
		if err != nil {
			return false, err
		}
		down = strings.TrimRight(down, "\n") + "\n" + forget
	}
	if err := s.execStep(ctx, down, true); err != nil {
		return true, &stepFailure{fmt.Sprintf("reverse %s failed: %v", id, err)}
	}
	return true, nil
}

type stepFailure struct{ msg string }

func (e *stepFailure) Error() string { return e.msg }

func phaseFor(active map[string][]string, step, total int, recovery bool) string {
	switch {
	case recovery:
		return workload.PhaseRecovery
	case step == 0:
		return workload.PhaseBaseline
	}
	for _, vs := range active {
		if len(vs) > 1 {
			return workload.PhaseMixed
		}
	}
	if step >= total {
		return workload.PhaseFinal
	}
	return workload.PhaseTransition
}

// window runs traffic for a step and evaluates the oracle.
func (s *session) window(ctx context.Context, afterSteps, total int, recovery bool, excluded map[string]bool) Checkpoint {
	return s.windowWith(ctx, afterSteps, total, recovery, excluded, nil)
}

// windowWith is window with the step's worker interruptions fired after half of the window's
// requests completed, while the rest are in flight (RL-FR-19).
func (s *session) windowWith(ctx context.Context, afterSteps, total int, recovery bool, excluded map[string]bool, wi *interruption) Checkpoint {
	act, ready := s.active()
	phase := phaseFor(act, afterSteps, total, recovery)
	count := s.env.Workload.Schedule.PerStep
	if afterSteps == 0 && s.env.Workload.Schedule.Warmup > 0 {
		count += s.env.Workload.Schedule.Warmup
	}
	seedStep := afterSteps
	if recovery {
		seedStep += 1000 * (1 + s.recoveryRound)
	}
	reqs := workload.Plan(s.env.Workload, s.env.Seed, seedStep, phase, act, planLedger(s.ledger.Snapshot(), afterSteps, recovery), count)
	_, classes := s.env.publishes()
	produced, pending := s.events.shapeEvents(reqs, classes, act, s.produced)
	s.produced = produced
	if len(pending) > 0 {
		s.env.emit(s.trace, Event{Kind: "events.pending", Step: afterSteps, Detail: "pending old events of retired producers: " + strings.Join(pending, ", ")})
	}
	reqs = s.shapeWindow(afterSteps, phase, reqs, act)
	outs := s.runner.RunHooked(ctx, reqs, len(reqs)/2, wi.hook())
	if wi != nil {
		wi.outs = outs
	}
	s.trace.Outcomes = append(s.trace.Outcomes, outs...)
	s.unsupportedOutcomes(afterSteps, outs)
	depths := s.settle(ctx, afterSteps, reqs)
	_, readyAfter := s.active()
	for k, v := range readyAfter {
		if v < ready[k] {
			ready[k] = v
		}
	}
	cp := Checkpoint{AfterSteps: afterSteps, Phase: phase, Active: act, Ready: ready, Actions: len(outs)}
	obs := oracle.Observations{Phase: phase, Step: afterSteps, Outcomes: outs, Ledger: s.ledger.Snapshot(), ReadyReplicas: ready, DB: s.db, ExcludedAcks: excluded, Pending: depths, Partitions: s.partitions}
	for _, inv := range s.env.Invariants {
		cp.Results = append(cp.Results, oracle.Evaluate(ctx, inv, obs))
	}
	s.trace.Checkpoints = append(s.trace.Checkpoints, cp)
	fails := 0
	for _, r := range cp.Results {
		if r.Status == oracle.Fail {
			fails++
		}
	}
	s.env.emit(s.trace, Event{Kind: "checkpoint", Step: afterSteps, Detail: fmt.Sprintf("phase %s, %d actions, %d invariant failures", phase, len(outs), fails)})
	return cp
}

// planLedger returns the acks a window may plan $ledger reads from. A recovery window reads only
// writes acknowledged before the recovery (Step <= afterSteps; recovery-time writes carry seed steps
// of 1000 and more), so read-after-write in recovery checks that the recovered topology reads what
// the versions under test wrote, not only what it wrote itself (RL-FR-23).
func planLedger(acks []workload.Ack, afterSteps int, recovery bool) []workload.Ack {
	if !recovery {
		return acks
	}
	out := make([]workload.Ack, 0, len(acks))
	for _, a := range acks {
		if a.Step <= afterSteps {
			out = append(out, a)
		}
	}
	return out
}

// snapshot takes a logical dump of the lab database (restore trials).
func (s *session) snapshot(ctx context.Context, afterSteps int) error {
	db := s.l.ByRole("database")
	if db == nil {
		return domain.E(domain.CodeInternal, "no database container")
	}
	argv := s.snapshotArgv()
	r, err := s.env.Runtime.Exec(ctx, s.l, db, argv, nil)
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return domain.E(domain.CodeInternal, "%s failed: %s", argv[0], tailStr(string(r.Stderr), 300))
	}
	if s.dbEngine() == lab.EngineMySQL {
		if err := s.recordMySQLManifest(ctx, r.Stdout); err != nil {
			return err
		}
	}
	s.trace.Snapshots[afterSteps] = r.Stdout
	s.trace.SnapshotAt[afterSteps] = domain.Now()
	s.env.emit(s.trace, Event{Kind: "snapshot", Step: afterSteps, Detail: fmt.Sprintf("%d bytes", len(r.Stdout))})
	return nil
}

func (s *session) restore(ctx context.Context, dump []byte) error {
	db := s.l.ByRole("database")
	// Terminate application sessions first so the restore is atomic from the apps' point of view.
	if pg, ok := s.db.(*labdb.DB); ok {
		_, _ = pg.ExecParams(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid() AND application_name <> 'rolloutlab-worker'", lab.DBName)
	}
	if s.dbEngine() == lab.EngineMySQL {
		if err := s.restoreMySQL(ctx, dump); err != nil {
			return domain.Wrap(domain.CodeOf(err), err, "mysql restore")
		}
		return nil
	}
	argv, stdin := s.restoreInput(dump)
	r, err := s.env.Runtime.Exec(ctx, s.l, db, argv, stdin)
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return domain.E(domain.CodeInternal, "%s restore failed: %s", argv[0], tailStr(string(r.Stderr), 300))
	}
	return nil
}

// RunOptions control a candidate run.
type RunOptions struct {
	LabID      string
	Snapshots  []int // take snapshots after these step counts
	StopOnFail bool
}

// Run executes the full candidate: baseline, every step with a traffic window, final checks.
func (e *Env) Run(ctx context.Context, actions []string, opt RunOptions) *Trace {
	s, err := e.open(ctx, opt.LabID)
	if err != nil {
		return &Trace{LabID: opt.LabID, Actions: actions, InfraError: err.Error()}
	}
	defer s.close(ctx)
	s.trace.Actions = actions
	e.drive(ctx, s, actions, opt)
	if s.trace.CompletedTo == len(actions) && s.trace.Failure == "" && s.trace.InfraError == "" {
		// A declared fault this complete run never injected was not tested (RL-FR-19).
		s.trace.Unsupported = append(s.trace.Unsupported, s.uninjectedFaults()...)
		s.trace.Unsupported = append(s.trace.Unsupported, s.unreplayedCorpora()...)
	}
	return s.trace
}

func (e *Env) drive(ctx context.Context, s *session, actions []string, opt RunOptions) {
	snap := map[int]bool{}
	for _, k := range opt.Snapshots {
		snap[k] = true
	}
	s.window(ctx, 0, len(actions), false, nil)
	if snap[0] {
		if err := s.snapshot(ctx, 0); err != nil {
			s.trace.InfraError = err.Error()
			return
		}
	}
	for i, a := range actions {
		if ctx.Err() != nil {
			s.trace.InfraError = ctx.Err().Error()
			return
		}
		s.faults(ctx, i+1)
		if err := s.apply(ctx, i+1, a); err != nil {
			var sf *stepFailure
			if errors.As(err, &sf) {
				s.trace.Failure = fmt.Sprintf("step %d %s: %s", i+1, a, sf.msg)
				s.window(ctx, i+1, len(actions), false, nil)
			} else {
				s.trace.InfraError = fmt.Sprintf("step %d %s: %v", i+1, a, err)
			}
			return
		}
		s.trace.CompletedTo = i + 1
		heal := s.netFaults(ctx, i+1)
		wi := s.workerInterrupts(i + 1)
		cp := s.windowWith(ctx, i+1, len(actions), false, nil, wi)
		herr := heal()
		if err := wi.finish(ctx); err != nil {
			s.faultError(i+1, err)
			return
		}
		if herr != nil {
			s.trace.InfraError = fmt.Sprintf("step %d: %v", i+1, herr)
			return
		}
		if snap[i+1] {
			if err := s.snapshot(ctx, i+1); err != nil {
				s.trace.InfraError = err.Error()
				return
			}
		}
		if opt.StopOnFail {
			for _, r := range cp.Results {
				if r.Status == oracle.Fail {
					return
				}
			}
		}
	}
}
