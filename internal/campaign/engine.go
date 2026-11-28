package campaign

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// Engine owns campaign lifecycle and execution.
type Engine struct {
	Store   storage.Store
	CAS     storage.CAS
	Planner *compiler.Planner
	// Runtime returns the lab runtime; nil or an error means labs are unavailable (MODEL_ONLY).
	Runtime  func() (lab.Runtime, error)
	Signer   *bundle.Signer
	Worker   string
	LeaseTTL time.Duration
	WorkDir  string
	Version  string

	mu      sync.Mutex
	running map[string]context.CancelFunc
}

func (e *Engine) leaseTTL() time.Duration {
	if e.LeaseTTL <= 0 {
		return 60 * time.Second
	}
	return e.LeaseTTL
}

// ---------- releases ----------

// ImportRelease loads a registry directory, resolves the named spec, builds the inventory (which
// reads source trees) and snapshots every input into the CAS so the release is immutable.
func (e *Engine) ImportRelease(ctx context.Context, project, dir, specFile, by string, imageIDs func(string) (string, bool)) (*Release, error) {
	reg, err := releases.LoadDir(dir)
	if err != nil {
		return nil, err
	}
	if reg.Project.ID != project {
		return nil, domain.E(domain.CodeInvalidInput, "registry declares project %q, not %q", reg.Project.ID, project)
	}
	spec, ok := reg.Releases[specFile]
	if !ok {
		return nil, domain.E(domain.CodeNotFound, "release spec %s is not listed in rolloutlab.yaml releases", specFile)
	}
	res, missing, err := releases.Resolve(spec, reg)
	if err != nil {
		return nil, err
	}
	if _, err := inventory.Build(reg, spec, inventory.Options{}); err != nil {
		return nil, err
	}
	rel := &Release{ID: domain.NewID("rel"), Project: project, SpecFile: specFile, Source: reg.Root, Snapshot: map[string]string{},
		Resolved: res, Missing: missing, Images: map[string]string{}, CreatedBy: by, CreatedAt: domain.Now()}
	for p, f := range reg.Files {
		d, err := storage.PutBytes(ctx, e.CAS, f.Data)
		if err != nil {
			return nil, err
		}
		rel.Snapshot[p] = d
	}
	for _, im := range reg.Images {
		if im.Digest != "" {
			rel.Images[im.Image] = im.Digest
			if imageIDs != nil {
				// A pinned digest must correspond to the local image content.
				if id, ok := imageIDs(im.Image); ok && id != im.Digest {
					rel.Missing = append(rel.Missing, releases.MissingInput{Kind: "image", Ref: im.Ref,
						Need: fmt.Sprintf("local image %s is %s but the pin is %s; re-run release pin", im.Image, id, im.Digest)})
				}
			}
		}
	}
	rec, err := storage.NewRecord(storage.KindRelease, project, rel.ID, rel)
	if err != nil {
		return nil, err
	}
	rec.Hash = res.Digest
	if err := e.Store.Put(ctx, rec); err != nil {
		return nil, err
	}
	return rel, nil
}

func (e *Engine) GetRelease(ctx context.Context, project, id string) (*Release, error) {
	r, err := e.Store.Get(ctx, storage.KindRelease, project, id)
	if err != nil {
		return nil, err
	}
	var rel Release
	return &rel, r.Decode(&rel)
}

// materialize writes the release snapshot into a fresh directory and loads it as a registry.
func (e *Engine) materialize(ctx context.Context, rel *Release) (*releases.Registry, string, error) {
	base := e.WorkDir
	if base == "" {
		base = os.TempDir()
	}
	dir, err := os.MkdirTemp(base, "rl-release-")
	if err != nil {
		return nil, "", err
	}
	for p, d := range rel.Snapshot {
		b, err := storage.ReadAll(ctx, e.CAS, d)
		if err != nil {
			return nil, dir, err
		}
		rp, err := releases.SafeRel(p)
		if err != nil {
			return nil, dir, err
		}
		dst := filepath.Join(dir, filepath.FromSlash(rp))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, dir, err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return nil, dir, err
		}
	}
	reg, err := releases.LoadDir(dir)
	return reg, dir, err
}

// ---------- approvals ----------

type Approval struct {
	Resource string    `json:"resource"`
	Digest   string    `json:"digest"`
	By       string    `json:"by"`
	At       time.Time `json:"at"`
	Comment  string    `json:"comment,omitempty"`
}

func approvalKey(resource, digest string) string { return resource + "@" + digest }

// Approve records a human approval of a digest-bound resource and re-validates waiting campaigns.
func (e *Engine) Approve(ctx context.Context, project, resource, digest, by, comment string) error {
	if !storage.ValidDigest(digest) {
		return domain.E(domain.CodeInvalidInput, "approval must name a sha256 digest")
	}
	a := Approval{Resource: resource, Digest: digest, By: by, At: domain.Now(), Comment: comment}
	rec, err := storage.NewRecord(storage.KindApproval, project, domain.NewID("apr"), a)
	if err != nil {
		return err
	}
	rec.Key = approvalKey(resource, digest)
	if err := e.Store.Put(ctx, rec); err != nil && !storage.IsConflict(err) {
		return err
	}
	_ = e.audit(ctx, project, by, "approve", resource+" "+digest)
	cs, _, err := e.Store.List(ctx, storage.KindCampaign, project, storage.ListQuery{Status: string(domain.StateWaitingApproval), Limit: 200})
	if err != nil {
		return err
	}
	for _, r := range cs {
		_, _ = e.revalidate(ctx, project, r.ID)
	}
	return nil
}

func (e *Engine) approved(ctx context.Context, project string, a releases.Approvable) bool {
	_, err := e.Store.GetByKey(ctx, storage.KindApproval, project, approvalKey(a.Resource, a.Digest))
	return err == nil
}

func (e *Engine) audit(ctx context.Context, project, actor, action, detail string) error {
	rec, err := storage.NewRecord(storage.KindAudit, project, domain.NewID("aud"), map[string]any{
		"actor": actor, "action": action, "detail": detail, "at": domain.Now()})
	if err != nil {
		return err
	}
	return e.Store.Put(ctx, rec)
}

// ---------- campaigns ----------

func (e *Engine) Get(ctx context.Context, project, id string) (*Campaign, int64, error) {
	r, err := e.Store.Get(ctx, storage.KindCampaign, project, id)
	if err != nil {
		return nil, 0, err
	}
	var c Campaign
	if err := r.Decode(&c); err != nil {
		return nil, 0, err
	}
	return &c, r.Version, nil
}

func (e *Engine) save(ctx context.Context, c *Campaign, version int64) (int64, error) {
	c.UpdatedAt = domain.Now()
	rec, err := storage.NewRecord(storage.KindCampaign, c.Project, c.ID, c)
	if err != nil {
		return 0, err
	}
	rec.Status = string(c.State)
	rec.Key = c.IdempotencyKey
	rec.Parent = c.Release
	rec.CreatedAt = c.CreatedAt
	out, err := e.Store.Update(ctx, rec, version)
	return out.Version, err
}

// mutate applies fn under optimistic concurrency, retrying on conflict.
func (e *Engine) mutate(ctx context.Context, project, id string, fn func(c *Campaign) error) (*Campaign, error) {
	for i := 0; i < 20; i++ {
		c, v, err := e.Get(ctx, project, id)
		if err != nil {
			return nil, err
		}
		if err := fn(c); err != nil {
			return nil, err
		}
		if _, err := e.save(ctx, c, v); err != nil {
			if storage.IsConflict(err) {
				time.Sleep(time.Duration(i+1) * 10 * time.Millisecond)
				continue
			}
			return nil, err
		}
		return c, nil
	}
	return nil, storage.ErrConflict
}

func (e *Engine) event(ctx context.Context, c *Campaign, typ string, data any) {
	_, _ = e.Store.AppendEvent(ctx, c.Project, c.ID, typ, data)
}

func (e *Engine) transition(ctx context.Context, c *Campaign, to domain.CampaignState, reason string) error {
	if c.State == to {
		return nil
	}
	if !domain.CanTransition(c.State, to) {
		return domain.E(domain.CodeConflict, "illegal transition %s -> %s", c.State, to)
	}
	c.History = append(c.History, Transition{From: c.State, To: to, At: domain.Now(), Reason: reason})
	c.State = to
	return nil
}

// setState persists a transition and emits an event.
func (e *Engine) setState(ctx context.Context, c *Campaign, to domain.CampaignState, reason string) (*Campaign, error) {
	out, err := e.mutate(ctx, c.Project, c.ID, func(x *Campaign) error {
		if x.CancelRequested && to != domain.StateCancelled && to != domain.StateCancelling && !to.Terminal() {
			return errCancelled
		}
		return e.transition(ctx, x, to, reason)
	})
	if err != nil {
		return nil, err
	}
	e.event(ctx, out, "state", map[string]any{"state": to, "reason": reason})
	return out, nil
}

var errCancelled = errors.New("campaign cancellation requested")

// Start creates (or returns, for a repeated idempotency key) a campaign and validates it.
func (e *Engine) Start(ctx context.Context, project, releaseID string, opt Options, by string) (*Campaign, bool, error) {
	if opt.IdempotencyKey != "" {
		if r, err := e.Store.GetByKey(ctx, storage.KindCampaign, project, opt.IdempotencyKey); err == nil {
			var c Campaign
			if err := r.Decode(&c); err != nil {
				return nil, false, err
			}
			if c.Release != releaseID || c.Mode != modeOf(opt) {
				return nil, false, domain.E(domain.CodeConflict, "idempotency key reused with different parameters")
			}
			return &c, false, nil
		}
	}
	rel, err := e.GetRelease(ctx, project, releaseID)
	if err != nil {
		return nil, false, err
	}
	now := domain.Now()
	c := &Campaign{ID: domain.NewID("cmp"), Project: project, Release: rel.ID, State: domain.StateDraft, Verdict: domain.VerdictPending,
		Mode: modeOf(opt), IdempotencyKey: opt.IdempotencyKey, Replay: opt.Replay, CreatedBy: by, Attempt: 1, PolicyID: rel.Resolved.Spec.PolicyRef,
		History: []Transition{}, CreatedAt: now, UpdatedAt: now}
	rec, err := storage.NewRecord(storage.KindCampaign, project, c.ID, c)
	if err != nil {
		return nil, false, err
	}
	rec.Status, rec.Key, rec.Parent = string(c.State), c.IdempotencyKey, c.Release
	if err := e.Store.Put(ctx, rec); err != nil {
		if storage.IsConflict(err) && opt.IdempotencyKey != "" {
			return e.Start(ctx, project, releaseID, opt, by)
		}
		return nil, false, err
	}
	e.event(ctx, c, "created", map[string]any{"release": rel.ID, "mode": c.Mode, "by": by})
	_ = e.audit(ctx, project, by, "campaign.start", c.ID)
	out, err := e.revalidate(ctx, project, c.ID)
	return out, true, err
}

func modeOf(o Options) string {
	if o.Mode == "model" {
		return "model"
	}
	return "full"
}

func (e *Engine) policyFor(reg *releases.Registry, id string) policy.Policy {
	if p, ok := reg.Policies[id]; ok {
		return p
	}
	return policy.Builtin()
}

// revalidate moves DRAFT/WAITING_* campaigns to QUEUED, WAITING_* or POLICY_DENIED.
func (e *Engine) revalidate(ctx context.Context, project, id string) (*Campaign, error) {
	c, _, err := e.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if c.State != domain.StateDraft && c.State != domain.StateWaitingApproval && c.State != domain.StateWaitingInput {
		return c, nil
	}
	if c, err = e.setState(ctx, c, domain.StateValidating, "validate inputs"); err != nil {
		return nil, err
	}
	rel, err := e.GetRelease(ctx, project, c.Release)
	if err != nil {
		return nil, err
	}
	reg, dir, err := e.materialize(ctx, rel)
	if dir != "" {
		defer os.RemoveAll(dir)
	}
	if err != nil {
		return e.fail(ctx, c, err)
	}
	spec := rel.Resolved.Spec
	pol := e.policyFor(reg, spec.PolicyRef)
	if !pol.RuntimeAllowed(spec.Runtime) {
		return e.finish(ctx, c, domain.StatePolicyDenied, domain.VerdictUnsupported, &ErrorInfo{Code: domain.CodePolicyDenied, Message: "runtime " + spec.Runtime + " is not allowed by policy " + pol.ID})
	}
	if err := pol.Validate(); err != nil {
		return e.finish(ctx, c, domain.StatePolicyDenied, domain.VerdictUnsupported, &ErrorInfo{Code: domain.CodePolicyDenied, Message: err.Error()})
	}
	budget := pol.Effective(policy.Budget{MaxPlans: spec.Budget.MaxPlans, MaxStates: spec.Budget.MaxStates, MaxTransitions: spec.Budget.MaxTransitions,
		MaxWallSeconds: spec.Budget.MaxWallSeconds, ParallelLabs: spec.Budget.ParallelLabs, MaxCandidateRuns: spec.Budget.MaxCandidateRuns, SolverTimeoutMs: spec.Budget.SolverTimeoutMs})
	missing := slices.Clone(rel.Missing)
	if c.Mode == "model" {
		// Model-only campaigns do not need images.
		missing = slices.DeleteFunc(missing, func(m releases.MissingInput) bool { return m.Kind == "image" })
	}
	var pending []releases.Approvable
	for _, a := range rel.Resolved.Approvables {
		if pol.RequiresApproval(a.Class) && !e.approved(ctx, project, a) {
			// Invariants excluded from the verdict (e.g. AI-suggested) do not block the campaign.
			if a.Class == "invariants" && excludedInvariant(rel, strings.TrimPrefix(a.Resource, "invariant:")) {
				continue
			}
			pending = append(pending, a)
		}
	}
	c, err = e.mutate(ctx, project, id, func(x *Campaign) error {
		x.Budget, x.PolicyID, x.WaitingFor, x.PendingApproval = budget, pol.ID, missing, pending
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch {
	case len(missing) > 0:
		return e.setState(ctx, c, domain.StateWaitingInput, fmt.Sprintf("%d inputs missing", len(missing)))
	case len(pending) > 0:
		return e.setState(ctx, c, domain.StateWaitingApproval, fmt.Sprintf("%d approvals pending", len(pending)))
	}
	return e.setState(ctx, c, domain.StateQueued, "inputs valid")
}

func excludedInvariant(rel *Release, id string) bool {
	for _, x := range rel.Resolved.Excluded {
		if x.Kind == "invariant" && x.Ref == id {
			return true
		}
	}
	return false
}

func (e *Engine) fail(ctx context.Context, c *Campaign, err error) (*Campaign, error) {
	code := domain.CodeOf(err)
	if code == "" {
		code = domain.CodeInternal
	}
	verdict := domain.VerdictInconclusive
	if code == domain.CodeInternal {
		verdict = domain.VerdictInfraError
	}
	return e.finish(ctx, c, domain.StateFailed, verdict, &ErrorInfo{Code: code, Message: err.Error()})
}

func (e *Engine) finish(ctx context.Context, c *Campaign, state domain.CampaignState, v domain.Verdict, ei *ErrorInfo) (*Campaign, error) {
	out, err := e.mutate(ctx, c.Project, c.ID, func(x *Campaign) error {
		if x.State.Terminal() {
			return nil
		}
		if err := e.transition(ctx, x, state, string(v)); err != nil {
			return err
		}
		x.Verdict, x.Error, x.Lease = v, ei, nil
		return nil
	})
	if err != nil {
		return nil, err
	}
	e.event(ctx, out, "finished", map[string]any{"state": state, "verdict": v, "error": ei})
	e.outbox(ctx, out)
	return out, nil
}

// outbox records a notification for integrations (CI status, webhooks) delivered asynchronously.
func (e *Engine) outbox(ctx context.Context, c *Campaign) {
	rec, err := storage.NewRecord(storage.KindOutbox, c.Project, domain.NewID("obx"), map[string]any{
		"campaign": c.ID, "state": c.State, "verdict": c.Verdict, "summary": c.Summary, "attempts": 0})
	if err == nil {
		rec.Status = "pending"
		rec.Key = c.ID + ":" + string(c.State) + fmt.Sprint(c.Attempt)
		_ = e.Store.Put(ctx, rec)
	}
}

// Cancel requests cancellation; running work observes it at the next heartbeat or stage boundary.
func (e *Engine) Cancel(ctx context.Context, project, id, by string) (*Campaign, error) {
	c, err := e.mutate(ctx, project, id, func(x *Campaign) error {
		if x.State.Terminal() {
			return domain.E(domain.CodeConflict, "campaign already %s", x.State)
		}
		x.CancelRequested = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	_ = e.audit(ctx, project, by, "campaign.cancel", id)
	e.mu.Lock()
	if cancel, ok := e.running[id]; ok {
		cancel()
	}
	e.mu.Unlock()
	if c.Lease == nil || c.Lease.Until.Before(domain.Now()) {
		// Not running anywhere: cancel immediately.
		if c, err = e.setState(ctx, c, domain.StateCancelling, "cancel requested by "+by); err != nil {
			return nil, err
		}
		return e.finish(ctx, c, domain.StateCancelled, domain.VerdictInconclusive, nil)
	}
	return e.setState(ctx, c, domain.StateCancelling, "cancel requested by "+by)
}

// Retry re-queues a failed or infra-errored campaign as a new attempt (same inputs).
func (e *Engine) Retry(ctx context.Context, project, id, by string) (*Campaign, error) {
	c, _, err := e.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if c.State != domain.StateFailed && c.State != domain.StateBudgetExhausted && c.Verdict != domain.VerdictInfraError {
		return nil, domain.E(domain.CodeConflict, "only failed, budget-exhausted or infra-error campaigns can be retried")
	}
	// Terminal records are immutable: a retry is a new campaign linked to the original.
	nc, _, err := e.Start(ctx, project, c.Release, Options{Mode: c.Mode}, by)
	if err != nil {
		return nil, err
	}
	nc, err = e.mutate(ctx, project, nc.ID, func(x *Campaign) error { x.Attempt = c.Attempt + 1; return nil })
	if err == nil {
		e.event(ctx, nc, "retry-of", map[string]any{"campaign": c.ID})
	}
	return nc, err
}

// ---------- worker ----------

// claim finds a QUEUED campaign (or one whose lease expired mid-run) and leases it.
func (e *Engine) claim(ctx context.Context) (*Campaign, error) {
	projects, err := e.Store.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, p := range projects {
		ids = append(ids, p.ID)
	}
	sort.Strings(ids)
	now := domain.Now()
	for _, p := range ids {
		for _, st := range []domain.CampaignState{domain.StateQueued, domain.StateModeling, domain.StatePlanning, domain.StateProvisioning,
			domain.StateRehearsing, domain.StateRecoveryTesting, domain.StateVerifying, domain.StatePackaging, domain.StateCancelling} {
			recs, _, err := e.Store.List(ctx, storage.KindCampaign, p, storage.ListQuery{Status: string(st), Limit: 50})
			if err != nil {
				return nil, err
			}
			for _, r := range recs {
				var c Campaign
				if err := r.Decode(&c); err != nil {
					continue
				}
				if c.Lease != nil && c.Lease.Until.After(now) {
					continue
				}
				if st == domain.StateCancelling {
					_, _ = e.finish(ctx, &c, domain.StateCancelled, domain.VerdictInconclusive, nil)
					continue
				}
				if st != domain.StateQueued {
					// The previous worker died: retry the campaign from the start (stages are deterministic).
					c.History = append(c.History, Transition{From: c.State, To: domain.StateRetrying, At: now, Reason: "lease expired"})
					c.History = append(c.History, Transition{From: domain.StateRetrying, To: domain.StateQueued, At: now, Reason: "requeued"})
					c.State = domain.StateQueued
					c.Attempt++
				}
				c.Lease = &Lease{Worker: e.Worker, Until: now.Add(e.leaseTTL())}
				if _, err := e.save(ctx, &c, r.Version); err != nil {
					continue // another worker won
				}
				return &c, nil
			}
		}
	}
	return nil, nil
}

// heartbeat extends the lease and propagates cancellation into ctx.
func (e *Engine) heartbeat(ctx context.Context, c *Campaign, cancel context.CancelFunc) {
	t := time.NewTicker(e.leaseTTL() / 3)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			x, err := e.mutate(context.WithoutCancel(ctx), c.Project, c.ID, func(x *Campaign) error {
				if x.Lease == nil || x.Lease.Worker != e.Worker {
					return domain.E(domain.CodeConflict, "lease lost")
				}
				x.Lease.Until = domain.Now().Add(e.leaseTTL())
				return nil
			})
			if err != nil || x.CancelRequested {
				cancel()
				return
			}
		}
	}
}

// RunOnce claims and executes one campaign. It reports whether work was found.
func (e *Engine) RunOnce(ctx context.Context) (bool, error) {
	c, err := e.claim(ctx)
	if err != nil || c == nil {
		return false, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	e.mu.Lock()
	if e.running == nil {
		e.running = map[string]context.CancelFunc{}
	}
	e.running[c.ID] = cancel
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		delete(e.running, c.ID)
		e.mu.Unlock()
	}()
	go e.heartbeat(runCtx, c, cancel)
	e.execute(runCtx, c)
	return true, nil
}

// Work runs the worker loop until ctx ends.
func (e *Engine) Work(ctx context.Context, idle time.Duration) {
	for ctx.Err() == nil {
		found, err := e.RunOnce(ctx)
		if err != nil || !found {
			select {
			case <-ctx.Done():
			case <-time.After(idle):
			}
		}
	}
}

// Result loads the stored result document.
func (e *Engine) Result(ctx context.Context, c *Campaign) (*Result, error) {
	if c.ResultDigest == "" {
		return nil, domain.E(domain.CodeNotFound, "campaign %s has no result yet", c.ID)
	}
	b, err := storage.ReadAll(ctx, e.CAS, c.ResultDigest)
	if err != nil {
		return nil, err
	}
	var r Result
	dec := json.NewDecoder(bytes.NewReader(b))
	return &r, dec.Decode(&r)
}

// Revalidate re-checks inputs and approvals of a waiting campaign.
func (e *Engine) Revalidate(ctx context.Context, project, id string) (*Campaign, error) {
	return e.revalidate(ctx, project, id)
}
