package benchlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// Lab runs one case's campaign and its replays. The engine implementation below drives the real
// campaign engine; unit tests use a fake.
type Lab interface {
	Campaign(ctx context.Context, c Case, dir string) (*CampaignOutcome, error)
	Replay(ctx context.Context, c Case, prev *CampaignOutcome) (*ReplayOutcome, error)
}

// Approver is the identity the harness records on the approvals of its generated inputs (the
// benchmark fixtures; approvals of real projects stay with people).
const Approver = "rolloutbench-lab-harness"

// EngineLab runs cases through campaign.Engine: full lab campaigns on the Docker lab runtime, or
// model-only campaigns when Docker is nil.
type EngineLab struct {
	E       *campaign.Engine
	Docker  *lab.DockerRuntime
	Timeout time.Duration
	// BundleDir keeps each case's signed bundle so a replay can run after a restart.
	BundleDir string

	mu       sync.Mutex
	projects map[string]bool
}

// NewEngineLab builds an engine on an in-memory metadata store with a persistent CAS and signing key
// under stateDir. docker selects the Docker lab runtime; without it campaigns are model-only.
func NewEngineLab(stateDir string, docker bool) (*EngineLab, error) {
	bin, err := compiler.FindPlanner()
	if err != nil {
		return nil, fmt.Errorf("planner binary: %w (scripts/dev/build-planner.sh; set ROLLOUTLAB_PLANNER)", err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	st, err := storage.NewMemStore("")
	if err != nil {
		return nil, err
	}
	cas, err := storage.NewFSCAS(filepath.Join(stateDir, "cas"))
	if err != nil {
		return nil, err
	}
	signer, err := bundle.LoadOrCreateSigner(filepath.Join(stateDir, "signing.key"))
	if err != nil {
		return nil, err
	}
	work := filepath.Join(stateDir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	l := &EngineLab{Timeout: 45 * time.Minute, BundleDir: filepath.Join(stateDir, "bundles"), projects: map[string]bool{},
		E: &campaign.Engine{Store: st, CAS: cas, Planner: &compiler.Planner{Binary: bin, Timeout: 5 * time.Minute}, Signer: signer,
			Worker: "rolloutbench-lab", LeaseTTL: 60 * time.Second, WorkDir: work, Version: BenchmarkVersion}}
	if docker {
		rt, err := lab.NewDockerRuntime()
		if err != nil {
			return nil, err
		}
		l.Docker = rt
		l.E.Runtime = func() (lab.Runtime, error) { return rt, nil }
	}
	return l, nil
}

func (l *EngineLab) ensureProject(ctx context.Context, project string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.projects[project] {
		return nil
	}
	rec, err := storage.NewRecord(storage.KindProject, project, project, map[string]string{"name": project})
	if err != nil {
		return err
	}
	rec.Project = project
	if err := l.E.Store.Put(ctx, rec); err != nil {
		return err
	}
	l.projects[project] = true
	return nil
}

// pin records the local image digests of every project image (the lab runs only pinned images).
func (l *EngineLab) pin(ctx context.Context, dir string) error {
	reg, err := releases.LoadDir(dir)
	if err != nil {
		return err
	}
	pins := releases.Lock{Images: map[string]string{}}
	for _, im := range reg.Project.Images {
		ii, err := l.Docker.C.ImageInspect(ctx, im.Image)
		if err != nil {
			return fmt.Errorf("image %s is not present locally (scripts/bench/lab.sh builds and pulls every image): %w", im.Image, err)
		}
		pins.Images[im.Ref] = ii.ID
	}
	return releases.WriteLock(dir, pins)
}

func (l *EngineLab) mode() string {
	if l.Docker == nil {
		return "model"
	}
	return "full"
}

// run starts a campaign of an imported release, approves its generated inputs and drives it.
func (l *EngineLab) run(ctx context.Context, project, releaseID string, opt campaign.Options) (*campaign.Campaign, *campaign.Result, error) {
	c, _, err := l.E.Start(ctx, project, releaseID, opt, Approver)
	if err != nil {
		return nil, nil, err
	}
	for _, a := range c.PendingApproval {
		if err := l.E.Approve(ctx, project, a.Resource, a.Digest, Approver, "generated RolloutBench lab input"); err != nil {
			return nil, nil, err
		}
	}
	rctx, cancel := context.WithTimeout(ctx, l.Timeout)
	defer cancel()
	if c, err = l.E.RunToCompletion(rctx, project, c.ID); err != nil {
		return nil, nil, err
	}
	if !c.State.Terminal() {
		return c, nil, fmt.Errorf("campaign %s stopped in %s: waiting for %+v", c.ID, c.State, c.WaitingFor)
	}
	res, err := l.E.Result(ctx, c)
	if err != nil {
		return c, nil, fmt.Errorf("campaign %s %s: %w (%+v)", c.ID, c.State, err, c.Error)
	}
	return c, res, nil
}

// Campaign runs the planner arm (model off) of one case.
func (l *EngineLab) Campaign(ctx context.Context, cs Case, dir string) (*CampaignOutcome, error) {
	project := cs.Base.Project
	if err := l.ensureProject(ctx, project); err != nil {
		return nil, err
	}
	if l.Docker != nil {
		if err := l.pin(ctx, dir); err != nil {
			return nil, err
		}
	}
	rel, err := l.E.ImportRelease(ctx, project, dir, "release.yaml", Approver, nil)
	if err != nil {
		return nil, err
	}
	c, res, err := l.run(ctx, project, rel.ID, campaign.Options{Mode: l.mode()})
	if err != nil {
		return nil, err
	}
	out := Outcome(res)
	out.CampaignID, out.BundleID = c.ID, c.BundleID
	out.StatesExplored = l.states(ctx, project, c.ID)
	if c.BundleID != "" && l.BundleDir != "" {
		_, zipb, err := l.E.Bundle(ctx, project, c.BundleID)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(l.BundleDir, 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(l.BundleDir, FileName(cs.ID)+".zip"), zipb, 0o600); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Replay reruns the campaign from its signed bundle (inputs only; nothing in the bundle executes)
// and reports whether IR, plan, verdict and inputs match (RL-NFR-05).
func (l *EngineLab) Replay(ctx context.Context, cs Case, prev *CampaignOutcome) (*ReplayOutcome, error) {
	if prev == nil || prev.BundleID == "" {
		return nil, errors.New("campaign produced no bundle to replay")
	}
	project := cs.Base.Project
	if err := l.ensureProject(ctx, project); err != nil {
		return nil, err
	}
	zipb, err := os.ReadFile(filepath.Join(l.BundleDir, FileName(cs.ID)+".zip"))
	if err != nil {
		return nil, err
	}
	keyID := bundle.KeyID(l.E.Signer.Pub)
	rel, spec, _, err := l.E.ImportBundleForReplay(ctx, project, zipb, []string{keyID}, Approver)
	if err != nil {
		return nil, err
	}
	_, res, err := l.run(ctx, project, rel.ID, campaign.Options{Mode: l.mode(), Replay: spec})
	if err != nil {
		return nil, err
	}
	out := &ReplayOutcome{Status: StatusOK, Verdict: string(res.Verdict)}
	if res.Replay != nil {
		out.Matches, out.Differences = res.Replay.Matches, res.Replay.Differences
	} else {
		out.Differences = []string{"result carries no replay report"}
	}
	return out, nil
}

func (l *EngineLab) states(ctx context.Context, project, id string) int {
	evs, err := l.E.Store.Events(ctx, project, id, 0, 10000)
	if err != nil {
		return 0
	}
	for _, ev := range evs {
		if ev.Type != "planned" {
			continue
		}
		var d struct {
			States int `json:"states"`
		}
		if json.Unmarshal(ev.Data, &d) == nil {
			return d.States
		}
	}
	return 0
}

// Outcome extracts what the harness keeps of a campaign result.
func Outcome(res *campaign.Result) *CampaignOutcome {
	out := &CampaignOutcome{Status: StatusOK, Verdict: string(res.Verdict), GatePassed: res.Gate.Passed, NegativeControl: res.NegativeControl,
		Exhaustive: res.Coverage.ProofScope.ExhaustiveWithinBounds, MaxStates: res.Coverage.ProofScope.MaxStates,
		CoverageGaps: len(res.Coverage.Gaps), LabRuntime: res.LabRuntime}
	if res.SelectedCandidate != nil {
		out.Selected = *res.SelectedCandidate
	}
	for _, cr := range res.Candidates {
		co := CandidateOutcome{ID: cr.ID, Origin: cr.Origin, Model: cr.ModelVerdict, Lab: cr.LabVerdict, Actions: cr.Actions}
		out.Candidates = append(out.Candidates, co)
		if cr.ID == "pr-author" && cr.Origin == "supplied" {
			c := co
			out.PRAuthor = &c
		}
		if cr.ID == out.Selected {
			out.SelectedActions = cr.Actions
		}
	}
	return out
}
