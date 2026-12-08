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
//
// Defence in depth (RL-NFR-14, RL-T-02): the engine itself refuses an invalid or untrusted bundle before
// anything is extracted or stored, refuses a bundle without a parseable plan.yaml, and refuses inputs that
// do not re-resolve to the release spec and release digests the signed manifest claims. Only then is the
// release persisted.
func (e *Engine) ImportBundleForReplay(ctx context.Context, project string, data []byte, trusted []string, by string) (*Release, *ReplaySpec, *bundle.Report, error) {
	rep := bundle.Inspect(data, trusted, domain.Now())
	if !rep.Valid || rep.Manifest == nil {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle failed verification: %v", rep.Problems)
	}
	if !rep.Trusted {
		return nil, nil, rep, domain.E(domain.CodePolicyDenied, "bundle signing key %s is not trusted; nothing was imported", rep.KeyID)
	}
	m := rep.Manifest
	if m.Project != project {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle belongs to project %s", m.Project)
	}
	specFile, _ := m.Scope["specFile"].(string)
	if specFile == "" {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle scope has no specFile")
	}
	releaseDigest, _ := m.Scope["releaseDigest"].(string)
	if releaseDigest == "" || m.ReleaseSpecDigest == "" {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle manifest does not bind a release spec digest and release digest")
	}
	rawPlan, ok := rep.Files["plan.yaml"]
	if !ok {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle has no plan.yaml")
	}
	var pd PlanDoc
	if err := yaml.Unmarshal(rawPlan, &pd); err != nil {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle plan.yaml is invalid: %v", err)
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
	if err := extractInputs(rep, dir); err != nil {
		return nil, nil, rep, err
	}
	rel, reg, err := e.loadRelease(project, dir, specFile, by, nil)
	if err != nil {
		return nil, nil, rep, err
	}
	if rel.Resolved.SpecDigest != m.ReleaseSpecDigest {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle inputs resolve to release spec digest %s, but the signed manifest claims %s",
			rel.Resolved.SpecDigest, m.ReleaseSpecDigest)
	}
	if rel.Resolved.Digest != releaseDigest {
		return nil, nil, rep, domain.E(domain.CodeInvalidInput, "bundle inputs resolve to release digest %s, but the signed manifest claims %s",
			rel.Resolved.Digest, releaseDigest)
	}
	// The temp directory is deleted below: record a stable marker instead of a dangling path.
	rel.Source = ReplaySourcePrefix + m.BundleID
	if err := e.storeRelease(ctx, rel, reg); err != nil {
		return nil, nil, rep, err
	}
	sp := &ReplaySpec{Bundle: m.BundleID, Verdict: m.Verdict, IRDigest: m.IRDigest, ReleaseSpecDigest: m.ReleaseSpecDigest, ReleaseDigest: releaseDigest, KeyID: rep.KeyID}
	for _, s := range pd.Steps {
		sp.Actions = append(sp.Actions, s.Action)
	}
	return rel, sp, rep, nil
}

// runOnceBounded is runOnce that returns at the latest StopGrace after ctx ended, even when the running
// campaign does not observe ctx (a stage blocked outside the context). The run keeps settling in the
// background; its lease expires or is released, so the reaper and a later worker take over.
func (e *Engine) runOnceBounded(ctx context.Context, only *string) (bool, error) {
	type outcome struct {
		found bool
		err   error
	}
	ch := make(chan outcome, 1)
	go func() {
		found, err := e.runOnce(ctx, only)
		ch <- outcome{found, err}
	}()
	select {
	case o := <-ch:
		return o.found, o.err
	case <-ctx.Done():
	}
	grace := e.StopGrace
	if grace <= 0 {
		grace = 10 * time.Second
	}
	select {
	case o := <-ch:
		return o.found, o.err
	case <-time.After(grace):
		return false, ctx.Err()
	}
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
		// A cancelled or expired context ends the drive: claiming again would only release the lease at
		// once and loop forever. The campaign stays non-terminal for the caller's cancel/reap path.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Only the target campaign: a local run must never pick up (and possibly fail) other work.
		found, err := e.runOnceBounded(ctx, &id)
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
