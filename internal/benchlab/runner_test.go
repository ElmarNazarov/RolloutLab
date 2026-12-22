package benchlab

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeLab struct {
	mu        sync.Mutex
	campaigns map[string]int
	replays   map[string]int
	failOnce  map[string]bool
	verdict   func(Case) *CampaignOutcome
}

func newFakeLab() *fakeLab {
	return &fakeLab{campaigns: map[string]int{}, replays: map[string]int{}, failOnce: map[string]bool{}}
}

func (f *fakeLab) Campaign(_ context.Context, c Case, dir string) (*CampaignOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, "release.yaml")); err != nil {
		return nil, err
	}
	f.campaigns[c.ID]++
	if f.failOnce[c.ID] {
		delete(f.failOnce, c.ID)
		return nil, errors.New("lab unavailable")
	}
	if f.verdict != nil {
		return f.verdict(c), nil
	}
	return &CampaignOutcome{Status: StatusOK, Verdict: "TESTED_PASS", GatePassed: true, BundleID: "b-" + c.ID}, nil
}

func (f *fakeLab) Replay(_ context.Context, c Case, prev *CampaignOutcome) (*ReplayOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replays[c.ID]++
	return &ReplayOutcome{Status: StatusOK, Verdict: prev.Verdict, Matches: true}, nil
}

func smallCatalogue(t *testing.T, n int) (*Catalogue, []Case) {
	t.Helper()
	cs := mustGenerate(t)
	cat := &Catalogue{Cases: cs, Holdout: map[string]bool{}, Definition: map[string]string{}, Input: map[string]string{}}
	for _, id := range SelectHoldout(cs, HoldoutSeed) {
		cat.Holdout[id] = true
	}
	var pick []Case
	for _, c := range cs {
		if c.Base.Dialect == "mysql" || len(pick) < n-1 && c.Base.Dialect == "postgres" {
			pick = append(pick, c)
		}
		if len(pick) == n {
			break
		}
	}
	return cat, pick
}

func newRunner(t *testing.T, l Lab, out string) *Runner {
	t.Helper()
	clock := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	return &Runner{RepoRoot: repoRoot, OutDir: out, WorkDir: t.TempDir(), Lab: l, Replays: 2, LabMode: "docker",
		Now: func() time.Time { clock = clock.Add(time.Second); return clock }}
}

// The harness is resumable: per-case results are written after each phase; a second run does no
// work for finished cases, retries a failed campaign, and reruns a case whose inputs changed.
func TestRunnerResumesAndWritesPerCaseResults(t *testing.T) {
	cat, cs := smallCatalogue(t, 4)
	out := t.TempDir()
	f := newFakeLab()
	f.failOnce[cs[1].ID] = true
	r := newRunner(t, f, out)
	if err := r.Run(context.Background(), cat, cs); err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		res, err := LoadResult(filepath.Join(out, "cases"), c.ID)
		if err != nil || res == nil {
			t.Fatalf("%s: no result file: %v", c.ID, err)
		}
		if res.Holdout != cat.Holdout[c.ID] || res.Label != c.Expected.Label || res.InputDigest == "" || res.LabMode != "docker" {
			t.Fatalf("%s: %+v", c.ID, res)
		}
		if res.ModelOn.Status != StatusNotRun || res.ModelOn.Reason == "" || res.AIBudget.Provider != "off" {
			t.Fatalf("%s: model-on arm must be NOT_RUN with a reason: %+v %+v", c.ID, res.ModelOn, res.AIBudget)
		}
		if c.ID == cs[1].ID {
			if res.Campaign.Status != StatusError || len(res.Replays) != 0 {
				t.Fatalf("failed campaign recorded as %+v", res.Campaign)
			}
			continue
		}
		if res.Campaign.Status != StatusOK || len(res.Replays) != 2 || res.Campaign.WallSeconds <= 0 {
			t.Fatalf("%s: campaign %+v replays %d", c.ID, res.Campaign, len(res.Replays))
		}
	}
	// Second run: only the failed case runs again.
	before := map[string]int{}
	for k, v := range f.campaigns {
		before[k] = v
	}
	if err := newRunner(t, f, out).Run(context.Background(), cat, cs); err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		want := before[c.ID]
		if c.ID == cs[1].ID {
			want++
		}
		if f.campaigns[c.ID] != want {
			t.Fatalf("%s: %d campaigns, want %d (resume)", c.ID, f.campaigns[c.ID], want)
		}
	}
	if res, _ := LoadResult(filepath.Join(out, "cases"), cs[1].ID); res.Campaign.Status != StatusOK || len(res.Replays) != 2 {
		t.Fatalf("retried case: %+v", res)
	}
	// A stale result (other inputs) is redone.
	res, _ := LoadResult(filepath.Join(out, "cases"), cs[0].ID)
	res.InputDigest = "sha256:stale"
	if err := SaveResult(filepath.Join(out, "cases"), res); err != nil {
		t.Fatal(err)
	}
	n := f.campaigns[cs[0].ID]
	if err := newRunner(t, f, out).Run(context.Background(), cat, cs); err != nil {
		t.Fatal(err)
	}
	if f.campaigns[cs[0].ID] != n+1 {
		t.Fatal("stale result not rerun")
	}
}

// Results of a model-only dry run are never mixed into a lab results directory (and vice versa).
func TestRunnerRefusesMixedLabModes(t *testing.T) {
	cat, cs := smallCatalogue(t, 1)
	out := t.TempDir()
	if err := newRunner(t, newFakeLab(), out).Run(context.Background(), cat, cs); err != nil {
		t.Fatal(err)
	}
	r := newRunner(t, newFakeLab(), out)
	r.LabMode = "model"
	if err := r.Run(context.Background(), cat, cs); err == nil || !strings.Contains(err.Error(), "lab mode") {
		t.Fatalf("mixed lab modes accepted: %v", err)
	}
}

// The linter arm reads the raw squawk output per case; MySQL cases are NOT_RUN (PostgreSQL only),
// a missing output is NOT_RUN, never a clean result.
func TestRunnerLinterArm(t *testing.T) {
	cat, cs := smallCatalogue(t, 3)
	out := t.TempDir()
	sq := t.TempDir()
	var pg, my *Case
	for i := range cs {
		switch cs[i].Base.Dialect {
		case "postgres":
			if pg == nil {
				pg = &cs[i]
			}
		case "mysql":
			my = &cs[i]
		}
	}
	if pg == nil || my == nil {
		t.Fatal("fixture needs a postgres and a mysql case")
	}
	if err := os.WriteFile(filepath.Join(sq, SquawkFile(pg.ID)), []byte("/data/x.sql:2:0: warning: ban-drop-column dropping a column may break existing clients\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newRunner(t, newFakeLab(), out)
	r.SquawkDir = sq
	if err := r.Run(context.Background(), cat, cs); err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		res, _ := LoadResult(filepath.Join(out, "cases"), c.ID)
		switch {
		case c.ID == pg.ID:
			if res.Linter.Status != StatusOK || !res.Linter.Breaking {
				t.Fatalf("pg linter %+v", res.Linter)
			}
		case c.ID == my.ID:
			if res.Linter.Status != StatusNotRun || !strings.Contains(res.Linter.Reason, "PostgreSQL") {
				t.Fatalf("mysql linter %+v", res.Linter)
			}
		default:
			if res.Linter.Status != StatusNotRun || res.Linter.Flagged {
				t.Fatalf("missing squawk output: %+v", res.Linter)
			}
		}
	}
}

// Exported SQL for the linter: every PostgreSQL case gets its SQL migrations in release order.
func TestExportSQL(t *testing.T) {
	_, cs := smallCatalogue(t, 3)
	dir := t.TempDir()
	n, err := ExportSQL(repoRoot, t.TempDir(), dir, cs)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("exported %d files, want the 2 PostgreSQL cases", n)
	}
	for _, c := range cs {
		b, err := os.ReadFile(filepath.Join(dir, SQLFile(c.ID)))
		if c.Base.Dialect == "mysql" {
			if err == nil {
				t.Fatalf("mysql case exported")
			}
			continue
		}
		if err != nil || !strings.Contains(string(b), "ALTER TABLE orders") || !strings.Contains(string(b), "-- rolloutbench migration") {
			t.Fatalf("%s: %v %q", c.ID, err, b)
		}
	}
}

// RL-NFR-05: the summary carries hardware, timings, AI budget, the holdout commitment and metrics.
func TestWriteSummary(t *testing.T) {
	cat, cs := smallCatalogue(t, 2)
	out := t.TempDir()
	if err := newRunner(t, newFakeLab(), out).Run(context.Background(), cat, cs); err != nil {
		t.Fatal(err)
	}
	host := Host{CPUModel: "Test CPU", LogicalCPUs: 8, MemTotalBytes: 32 << 30, DockerVersion: "27.0"}
	p := filepath.Join(out, "summary.json")
	s, err := WriteSummary(p, cat, filepath.Join(out, "cases"), host, SummaryOptions{Replays: 2, LabMode: "docker", SetupSeconds: 42})
	if err != nil {
		t.Fatal(err)
	}
	if s.Host.CPUModel != "Test CPU" || s.AIBudget.Provider != "off" || s.ModelOn.Status != StatusNotRun || s.Holdout.Commitment == "" || s.SetupSeconds != 42 {
		t.Fatalf("summary %+v", s)
	}
	if s.Metrics.Cases != len(cat.Cases) || s.Metrics.Run != len(cs) {
		t.Fatalf("metrics over %d cases, %d run", s.Metrics.Cases, s.Metrics.Run)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}
