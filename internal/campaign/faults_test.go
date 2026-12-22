package campaign

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal/rehearsaltest"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// faultPlan records the storage call sites of a run (record mode) or fails exactly one of them once
// (fault mode). A site is an operation plus the chain of non-test campaign frames that issued it, so
// the same store call reached from two stages are two sites (RL-NFR-17 fault injection).
type faultPlan struct {
	mu     sync.Mutex
	record bool
	seen   map[string]bool
	order  []string
	target string
	match  [2]string
	fired  bool
}

var errInjected = errors.New("injected storage fault")

func campaignSite(op string) string {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var chain []string
	for {
		fr, more := frames.Next()
		if strings.Contains(fr.Function, "internal/campaign.") && !strings.HasSuffix(fr.File, "_test.go") {
			fn := fr.Function[strings.LastIndex(fr.Function, ".")+1:]
			chain = append(chain, fmt.Sprintf("%s:%s:%d", filepath.Base(fr.File), fn, fr.Line))
		}
		if !more {
			break
		}
	}
	return op + "@" + strings.Join(chain, "<")
}

func (f *faultPlan) hit(op string) error {
	site := campaignSite(op)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.record {
		if !f.seen[site] {
			f.seen[site] = true
			f.order = append(f.order, site)
		}
		return nil
	}
	if !f.fired && f.match[0] != "" && strings.HasPrefix(site, f.match[0]+"@") && regexp.MustCompile(f.match[1]).MatchString(site) {
		f.fired = true
		return errInjected
	}
	if !f.fired && f.target != "" && site == f.target {
		f.fired = true
		return errInjected
	}
	return nil
}

// armMatch fails the first call of op whose site chain matches the regular expression frame.
func (f *faultPlan) armMatch(op, frame string) {
	f.mu.Lock()
	f.record, f.target, f.fired = false, "", false
	f.match = [2]string{op, frame}
	f.mu.Unlock()
}

func (f *faultPlan) arm(target string) {
	f.mu.Lock()
	f.record, f.target, f.fired = target == "", target, false
	f.match = [2]string{}
	f.mu.Unlock()
}

func (f *faultPlan) wasFired() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fired
}

// faultStore routes every store operation through a faultPlan.
type faultStore struct {
	storage.Store
	p *faultPlan
}

func (s faultStore) Put(ctx context.Context, r storage.Record) error {
	if err := s.p.hit("Put:" + string(r.Kind)); err != nil {
		return err
	}
	return s.Store.Put(ctx, r)
}

func (s faultStore) Update(ctx context.Context, r storage.Record, v int64) (storage.Record, error) {
	if err := s.p.hit("Update:" + string(r.Kind)); err != nil {
		return storage.Record{}, err
	}
	return s.Store.Update(ctx, r, v)
}

func (s faultStore) Get(ctx context.Context, kind storage.Kind, project, id string) (storage.Record, error) {
	if err := s.p.hit("Get:" + string(kind)); err != nil {
		return storage.Record{}, err
	}
	return s.Store.Get(ctx, kind, project, id)
}

func (s faultStore) GetByKey(ctx context.Context, kind storage.Kind, project, key string) (storage.Record, error) {
	if err := s.p.hit("GetByKey:" + string(kind)); err != nil {
		return storage.Record{}, err
	}
	return s.Store.GetByKey(ctx, kind, project, key)
}

func (s faultStore) List(ctx context.Context, kind storage.Kind, project string, q storage.ListQuery) ([]storage.Record, string, error) {
	if err := s.p.hit("List:" + string(kind)); err != nil {
		return nil, "", err
	}
	return s.Store.List(ctx, kind, project, q)
}

func (s faultStore) Commit(ctx context.Context, b storage.Batch) (storage.Record, error) {
	if err := s.p.hit("Commit"); err != nil {
		return storage.Record{}, err
	}
	return s.Store.Commit(ctx, b)
}

func (s faultStore) ListAllProjects(ctx context.Context) ([]storage.Record, error) {
	if err := s.p.hit("ListAllProjects"); err != nil {
		return nil, err
	}
	return s.Store.ListAllProjects(ctx)
}

func (s faultStore) AppendEvent(ctx context.Context, project, campaign, typ string, data any) (int64, error) {
	if err := s.p.hit("AppendEvent"); err != nil {
		return 0, err
	}
	return s.Store.AppendEvent(ctx, project, campaign, typ, data)
}

// faultCAS routes every CAS operation through a faultPlan.
type faultCAS struct {
	storage.CAS
	p *faultPlan
}

func (c faultCAS) Put(ctx context.Context, r io.Reader) (string, int64, error) {
	if err := c.p.hit("CAS.Put"); err != nil {
		return "", 0, err
	}
	return c.CAS.Put(ctx, r)
}

func (c faultCAS) Get(ctx context.Context, d string) (io.ReadCloser, error) {
	if err := c.p.hit("CAS.Get"); err != nil {
		return nil, err
	}
	return c.CAS.Get(ctx, d)
}

// faultEngine is a planner engine whose store and CAS go through one faultPlan (record mode).
func faultEngine(t *testing.T) (*Engine, *faultPlan) {
	t.Helper()
	e := engine(t)
	p := &faultPlan{record: true, seen: map[string]bool{}}
	e.Store = faultStore{Store: e.Store, p: p}
	e.CAS = faultCAS{CAS: e.CAS, p: p}
	return e, p
}

// drive runs a campaign until it is terminal, tolerating the transient errors an injected fault
// returns to the driver itself.
func drive(t *testing.T, e *Engine, c *Campaign) *Campaign {
	t.Helper()
	for i := 0; i < 8; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		got, err := e.RunToCompletion(ctx, c.Project, c.ID)
		cancel()
		if err == nil && got.State.Terminal() {
			return got
		}
	}
	got, _, err := e.Get(context.Background(), c.Project, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Fatalf("campaign not terminal after the fault: state %s", got.State)
	return nil
}

// assertSettledHonestly checks the verdict-integrity invariants of a terminal campaign (RL-FR-22,
// RL-FR-26): a campaign that did not complete never passes, carries no bundle and keeps at most an
// INCONCLUSIVE, blocking result; a completed one stores the verdict it reports, and its bundle (if
// any) is served and signed with that verdict, otherwise the result discloses that no bundle exists.
// Every other bundle stored for the campaign is revoked.
func assertSettledHonestly(t *testing.T, e *Engine, c *Campaign) {
	t.Helper()
	ctx := context.Background()
	var res *Result
	if c.ResultDigest != "" {
		r, err := e.Result(ctx, c)
		if err != nil {
			t.Fatalf("stored result unreadable: %v", err)
		}
		res = r
	}
	if c.State == domain.StateCompleted {
		if res == nil || res.Verdict != c.Verdict {
			t.Fatalf("completed campaign verdict %s, stored result %+v", c.Verdict, res)
		}
		if c.Summary == nil || c.Summary.Gate.Passed != res.Gate.Passed {
			t.Fatalf("summary %+v disagrees with the stored gate %+v", c.Summary, res.Gate)
		}
		if res.Gate.Passed && c.Verdict != domain.VerdictTestedPass {
			t.Fatalf("gate passed for verdict %s", c.Verdict)
		}
		if c.BundleID == "" {
			found := false
			for _, u := range res.Coverage.Untested {
				found = found || strings.HasPrefix(u, "bundle not produced: ")
			}
			if !found {
				t.Fatalf("completed without a bundle and without disclosing it: %v", res.Coverage.Untested)
			}
		} else {
			br, _, err := e.Bundle(ctx, c.Project, c.BundleID)
			if err != nil {
				t.Fatalf("linked bundle not served: %v", err)
			}
			if br.Manifest.Verdict != string(c.Verdict) {
				t.Fatalf("bundle signs %s, campaign is %s", br.Manifest.Verdict, c.Verdict)
			}
		}
	} else {
		if c.Verdict == domain.VerdictTestedPass || c.BundleID != "" {
			t.Fatalf("state %s verdict %s bundle %q", c.State, c.Verdict, c.BundleID)
		}
		if c.Summary != nil && c.Summary.Gate.Passed {
			t.Fatalf("state %s keeps a passing summary gate", c.State)
		}
		if res != nil && (res.Verdict != domain.VerdictInconclusive || res.Gate.Passed || res.SelectedCandidate != nil) {
			t.Fatalf("state %s keeps result verdict %s gate %+v", c.State, res.Verdict, res.Gate)
		}
	}
	recs, _, err := e.Store.List(ctx, storage.KindBundle, c.Project, storage.ListQuery{Parent: c.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		var br BundleRecord
		if err := r.Decode(&br); err != nil {
			t.Fatal(err)
		}
		if br.ID != c.BundleID && br.Revoked == "" {
			t.Fatalf("bundle %s of campaign %s (%s) is neither linked nor revoked", br.ID, c.ID, c.State)
		}
	}
}

// RL-NFR-09, RL-NFR-10, RL-FR-22, RL-FR-26, RL-NFR-17: every store and CAS call a full in-memory lab
// campaign makes is failed once, one call site per subtest. Whatever the failing call, the campaign
// settles: it never reports a pass it did not store, never keeps a passing gate or a bundle when it
// did not complete, never leaves an unrevoked stray bundle and never leaks a lab.
func TestPipelineSettlesHonestlyAfterAnyStorageFault(t *testing.T) {
	e, p := faultEngine(t)
	rt := &rehearsaltest.Runtime{}
	c := fakeCampaign(t, e, rt, Options{}, nil)
	p.arm("")
	p.mu.Lock()
	p.seen, p.order = map[string]bool{}, nil
	p.mu.Unlock()
	c = drive(t, e, c)
	if c.Verdict != domain.VerdictTestedPass {
		t.Fatalf("baseline verdict %s", c.Verdict)
	}
	assertSettledHonestly(t, e, c)
	p.mu.Lock()
	sites := append([]string(nil), p.order...)
	p.mu.Unlock()
	sort.Strings(sites)
	t.Logf("%d storage call sites", len(sites))
	if len(sites) < 20 {
		t.Fatalf("only %d call sites recorded: %v", len(sites), sites)
	}
	var fired atomic.Int64
	t.Run("sites", func(t *testing.T) {
		for i, site := range sites {
			t.Run(fmt.Sprintf("site%03d", i), func(t *testing.T) {
				t.Parallel()
				e, p := faultEngine(t)
				rt := &rehearsaltest.Runtime{}
				c := fakeCampaign(t, e, rt, Options{}, nil)
				p.arm(site)
				c = drive(t, e, c)
				if p.wasFired() {
					fired.Add(1)
				}
				p.arm("")
				assertSettledHonestly(t, e, c)
				if n := rt.Open(); n != 0 {
					t.Fatalf("fault at %s left %d labs open", site, n)
				}
			})
		}
	})
	if n := fired.Load(); n < int64(len(sites))/2 {
		t.Fatalf("only %d of %d faults fired", n, len(sites))
	}
}

// RL-NFR-10, RL-FR-22: a store failure while the plan digest is recorded fails the campaign as
// INFRA_ERROR instead of crashing the worker. Regression: pipeline() assigned the nil campaign that
// a failed mutateF returns to r.c, and afterRun dereferenced it (nil pointer panic outside guarded).
func TestPlanDigestWriteFailureFailsCampaignWithoutCrash(t *testing.T) {
	for _, op := range []string{"Get:campaigns", "Update:campaigns"} {
		t.Run(op, func(t *testing.T) {
			e, p := faultEngine(t)
			rt := &rehearsaltest.Runtime{}
			c := fakeCampaign(t, e, rt, Options{}, nil)
			p.armMatch(op, `mutateF:\d+<pipeline\.go:pipeline:`)
			c = drive(t, e, c)
			if !p.wasFired() {
				t.Fatal("fault did not fire")
			}
			if c.State != domain.StateFailed || c.Verdict != domain.VerdictInfraError || c.Error == nil || !strings.Contains(c.Error.Message, errInjected.Error()) {
				t.Fatalf("state %s verdict %s error %+v", c.State, c.Verdict, c.Error)
			}
			assertSettledHonestly(t, e, c)
		})
	}
}
