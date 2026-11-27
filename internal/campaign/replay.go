package campaign

import (
	"context"
	"os"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// ImportBundleForReplay verifies a bundle, extracts its inputs (data only) and imports them as a
// new release. Nothing from the bundle is executed: recipes are re-validated like any other input.
func (e *Engine) ImportBundleForReplay(ctx context.Context, project string, data []byte, trusted []string, by string) (*Release, *ReplaySpec, *bundle.Report, error) {
	rep := bundle.Inspect(data, trusted, domain.Now())
	if !rep.Valid {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle failed verification: %v", rep.Problems)
	}
	m := rep.Manifest
	if m.Project != project {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle belongs to project %s", m.Project)
	}
	specFile, _ := m.Scope["specFile"].(string)
	if specFile == "" {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle scope has no specFile")
	}
	base := e.WorkDir
	if base == "" {
		base = os.TempDir()
	}
	dir, err := os.MkdirTemp(base, "rl-replay-")
	if err != nil {
		return nil, nil, rep, err
	}
	defer os.RemoveAll(dir)
	if err := bundle.ExtractInputs(rep, dir); err != nil {
		return nil, nil, rep, err
	}
	rel, err := e.ImportRelease(ctx, project, dir, specFile, by, nil)
	if err != nil {
		return nil, nil, rep, err
	}
	var pd PlanDoc
	_ = yaml.Unmarshal(rep.Files["plan.yaml"], &pd)
	sp := &ReplaySpec{Bundle: m.BundleID, Verdict: m.Verdict, IRDigest: m.IRDigest}
	for _, s := range pd.Steps {
		sp.Actions = append(sp.Actions, s.Action)
	}
	return rel, sp, rep, nil
}

// RunToCompletion drives the worker inline until the campaign is terminal (CLI local mode).
func (e *Engine) RunToCompletion(ctx context.Context, project, id string) (*Campaign, error) {
	for {
		c, _, err := e.Get(ctx, project, id)
		if err != nil {
			return nil, err
		}
		if c.State.Terminal() || c.State == domain.StateWaitingApproval || c.State == domain.StateWaitingInput {
			return c, nil
		}
		found, err := e.RunOnce(ctx)
		if err != nil {
			return nil, err
		}
		if !found {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
}
