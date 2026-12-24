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
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/metrics"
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

	// TrustedKeys lists the bundle signing keys trusted besides this engine's own signing key (the
	// ROLLOUTLAB_TRUSTED_KEYS of the plane). Retry of a replay campaign re-checks its bundle's key
	// against it (RL-NFR-14). nil trusts only the engine's own key.
	TrustedKeys func() []string
	// Sinks receive the outbox notifications of terminal campaigns (DispatchOutbox, RL-NFR-09).
	Sinks []OutboxSink
	// StopGrace bounds how long RunToCompletion waits for a running campaign to settle after its
	// context ended before it returns anyway (default 10s).
	StopGrace time.Duration

	// Metrics receives queue, lease, budget and integrity instruments (nil: none; RL-NFR-08, §13).
	Metrics *metrics.Campaign
	// MaxQueuedPerProject bounds a project's backlog of campaigns waiting for a worker; a submission
	// beyond it is refused with RESOURCE_LIMIT (0: policy.DefaultQueuedCampaigns; RL-NFR-08).
	MaxQueuedPerProject int
	// MaxQueuedGlobal bounds the campaigns waiting for a worker across all projects; beyond it a
	// submission is shed with a server-scoped RESOURCE_LIMIT (0: policy.DefaultQueuedCampaignsGlobal).
	MaxQueuedGlobal int

	mu      sync.Mutex
	running map[string]context.CancelFunc
	admit   map[string]*sync.Mutex // per-project admission locks (lockAdmission)

	// testHookAfterPending runs in revalidate after pending approvals were computed (tests only).
	testHookAfterPending func()
	// testHookClaimCounted runs in claim after the project's running campaigns were counted (tests only).
	testHookClaimCounted func()
	// testHookPipelineStart runs first in the pipeline; an error ends the pipeline (tests only).
	testHookPipelineStart func() error
	// testHookBundleStored runs in packageBundle after the bundle record was stored (tests only).
	testHookBundleStored func()
}

// MaxAttempts caps lease expiries (Campaign.Crashes) of one campaign; a campaign that keeps killing its
// worker is failed as INFRA_ERROR instead of crash-looping (RL-NFR-10). Leases released by a graceful
// shutdown and new Retry campaigns do not count.
const MaxAttempts = 3

// LabRuntimes are the runtime profiles the lab actually implements. Full campaigns naming any other
// profile are UNSUPPORTED: evidence must never claim a profile that did not run. compose-pg-rabbitmq
// runs the topology's RabbitMQ broker and compose-pg-kafka its apache/kafka broker (single-node
// KRaft) and delivers workload events to it (RL-FR-16); without such a broker in the topology the
// lab reports an UNKNOWN coverage gap (rehearsal.NewEnv). compose-mysql runs a MySQL 8 lab
// database; a topology database of another engine than the profile names is an UNKNOWN coverage
// gap too (RL-FR-11, RL-FR-13).
var LabRuntimes = []string{"compose-pg", "compose-pg-rabbitmq", "compose-pg-kafka", "compose-mysql"}

// ForwardOnlyResource is the approval resource for a forward-only risk exception. The approval is bound
// to the release spec digest: Approve(project, ForwardOnlyResource, specDigest, ...).
const ForwardOnlyResource = "forward-only"

// stale reports whether a non-running record has not been touched for longer than a lease TTL.
func (e *Engine) stale(c *Campaign) bool {
	return domain.Now().Sub(c.UpdatedAt) > e.leaseTTL()
}

// fence identifies one execution attempt. Writes made on behalf of a run are refused once the run no
// longer holds the campaign lease, so a worker that lost its lease cannot touch another worker's run.
type fence struct {
	worker  string
	attempt int
}

var errLeaseLost = errors.New("campaign lease lost to another worker or attempt")

var errAlreadyTerminal = errors.New("campaign already terminal")

func (f fence) check(x *Campaign) error {
	if f.worker == "" {
		return nil
	}
	if x.Lease == nil || x.Lease.Worker != f.worker || x.Attempt != f.attempt {
		return errLeaseLost
	}
	return nil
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
	rel, reg, err := e.loadRelease(project, dir, specFile, by, imageIDs)
	if err != nil {
		return nil, err
	}
	if err := e.storeRelease(ctx, rel, reg); err != nil {
		return nil, err
	}
	return rel, nil
}

// loadRelease resolves a registry directory into a Release without persisting anything.
func (e *Engine) loadRelease(project, dir, specFile, by string, imageIDs func(string) (string, bool)) (*Release, *releases.Registry, error) {
	reg, err := releases.LoadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	if reg.Project.ID != project {
		return nil, nil, domain.E(domain.CodeInvalidInput, "registry declares project %q, not %q", reg.Project.ID, project)
	}
	spec, ok := reg.Releases[specFile]
	if !ok {
		return nil, nil, domain.E(domain.CodeNotFound, "release spec %s is not listed in rolloutlab.yaml releases", specFile)
	}
	res, missing, err := releases.Resolve(spec, reg)
	if err != nil {
		return nil, nil, err
	}
	if _, err := inventory.Build(reg, spec, inventory.Options{}); err != nil {
		return nil, nil, err
	}
	rel := &Release{ID: domain.NewID("rel"), Project: project, SpecFile: specFile, Source: reg.Root, Snapshot: map[string]string{},
		Resolved: res, Missing: missing, Images: map[string]string{}, CreatedBy: by, CreatedAt: domain.Now()}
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
	return rel, reg, nil
}

// storeRelease snapshots every input into the CAS and persists the release record.
func (e *Engine) storeRelease(ctx context.Context, rel *Release, reg *releases.Registry) error {
	for p, f := range reg.Files {
		d, err := storage.PutBytes(ctx, e.CAS, f.Data)
		if err != nil {
			return err
		}
		rel.Snapshot[p] = d
	}
	rec, err := storage.NewRecord(storage.KindRelease, rel.Project, rel.ID, rel)
	if err != nil {
		return err
	}
	rec.Hash = rel.Resolved.Digest
	return e.Store.Put(ctx, rec)
}

func (e *Engine) GetRelease(ctx context.Context, project, id string) (*Release, error) {
	r, err := e.Store.Get(ctx, storage.KindRelease, project, id)
	if err != nil {
		return nil, err
	}
	var rel Release
	return &rel, r.Decode(&rel)
}

// MaterializeRelease writes the release snapshot into a fresh directory and loads it as a registry.
// The caller removes the returned directory. Use it to re-resolve releases whose Source is not a live
// directory (for example replay imports, Source "bundle:<id>").
func (e *Engine) MaterializeRelease(ctx context.Context, rel *Release) (*releases.Registry, string, error) {
	return e.materialize(ctx, rel)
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
	// Collect every waiting campaign first (all pages), then revalidate: revalidating changes the status
	// the listing filters on.
	var ids []string
	cursor := ""
	for {
		cs, next, err := e.Store.List(ctx, storage.KindCampaign, project, storage.ListQuery{Status: string(domain.StateWaitingApproval), Limit: 200, Cursor: cursor})
		if err != nil {
			return err
		}
		for _, r := range cs {
			ids = append(ids, r.ID)
		}
		if next == "" || len(cs) == 0 {
			break
		}
		cursor = next
	}
	for _, id := range ids {
		_, _ = e.revalidate(ctx, project, id)
	}
	return nil
}

// ForwardOnlyApproved reports whether a human approved forward-only risk for exactly this release spec
// digest. It is only one half of the exception: the policy must also set recovery.allowForwardOnly.
func (e *Engine) ForwardOnlyApproved(ctx context.Context, project, specDigest string) bool {
	return specDigest != "" && e.approved(ctx, project, releases.Approvable{Resource: ForwardOnlyResource, Digest: specDigest})
}

func (e *Engine) allApproved(ctx context.Context, project string, as []releases.Approvable) bool {
	for _, a := range as {
		if !e.approved(ctx, project, a) {
			return false
		}
	}
	return true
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

// mutateF is mutate guarded by a run fence: it fails with errLeaseLost when the run no longer owns the campaign.
func (e *Engine) mutateF(ctx context.Context, project, id string, f fence, fn func(c *Campaign) error) (*Campaign, error) {
	return e.mutate(ctx, project, id, func(x *Campaign) error {
		if err := f.check(x); err != nil {
			return err
		}
		return fn(x)
	})
}

// effects are the events and outbox rows a campaign change implies. They are committed in the same
// atomic write as the change itself, so no crash can leave a state without its event or its
// notification (RL-NFR-09).
type effects struct {
	events []storage.EventInput
	puts   []storage.Record
}

func (fx *effects) event(c *Campaign, typ string, data any) {
	fx.events = append(fx.events, storage.EventInput{Project: c.Project, Campaign: c.ID, Type: typ, Data: data})
}

// outbox adds the notification of a terminal campaign. Its key (campaign, state, attempt) makes a
// second notification for the same ending a conflict, so it is written at most once.
func (fx *effects) outbox(c *Campaign) error {
	rec, err := outboxRecord(c)
	if err != nil {
		return err
	}
	fx.puts = append(fx.puts, rec)
	return nil
}

// commit saves c at version together with its effects in one atomic write.
func (e *Engine) commit(ctx context.Context, c *Campaign, version int64, fx effects) (int64, error) {
	if len(fx.events) == 0 && len(fx.puts) == 0 {
		return e.save(ctx, c, version)
	}
	c.UpdatedAt = domain.Now()
	rec, err := storage.NewRecord(storage.KindCampaign, c.Project, c.ID, c)
	if err != nil {
		return 0, err
	}
	rec.Status, rec.Key, rec.Parent, rec.CreatedAt = string(c.State), c.IdempotencyKey, c.Release, c.CreatedAt
	out, err := e.Store.Commit(ctx, storage.Batch{Update: &rec, ExpectVersion: version, Puts: fx.puts, Events: fx.events})
	return out.Version, err
}

// mutate applies fn under optimistic concurrency, retrying on conflict.
func (e *Engine) mutate(ctx context.Context, project, id string, fn func(c *Campaign) error) (*Campaign, error) {
	return e.mutateWith(ctx, project, id, func(c *Campaign) (effects, error) { return effects{}, fn(c) })
}

// mutateWith is mutate for a change that implies events or outbox rows: they are committed with it.
func (e *Engine) mutateWith(ctx context.Context, project, id string, fn func(c *Campaign) (effects, error)) (*Campaign, error) {
	for i := 0; i < 20; i++ {
		c, v, err := e.Get(ctx, project, id)
		if err != nil {
			return nil, err
		}
		fx, err := fn(c)
		if err != nil {
			return nil, err
		}
		if _, err := e.commit(ctx, c, v, fx); err != nil {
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
	return e.setStateF(ctx, c, to, reason, fence{})
}

// setStateF is setState fenced to one execution attempt.
func (e *Engine) setStateF(ctx context.Context, c *Campaign, to domain.CampaignState, reason string, f fence) (*Campaign, error) {
	return e.mutateWith(ctx, c.Project, c.ID, func(x *Campaign) (effects, error) {
		var fx effects
		if err := f.check(x); err != nil {
			return fx, err
		}
		if x.CancelRequested && to != domain.StateCancelled && to != domain.StateCancelling && !to.Terminal() {
			return fx, errCancelled
		}
		if err := e.transition(ctx, x, to, reason); err != nil {
			return fx, err
		}
		fx.event(x, "state", map[string]any{"state": to, "reason": reason})
		return fx, nil
	})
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
			if c.Release != releaseID || c.Mode != modeOf(opt) || !sameTrial(c.Trial, opt.Trial) {
				return nil, false, domain.E(domain.CodeConflict, "idempotency key reused with different parameters")
			}
			if (c.State == domain.StateDraft || c.State == domain.StateValidating) && e.stale(&c) {
				// The creating request crashed mid-validation: finish validating it now.
				out, err := e.revalidate(ctx, project, c.ID)
				return out, false, err
			}
			return &c, false, nil
		}
	}
	rel, err := e.GetRelease(ctx, project, releaseID)
	if err != nil {
		return nil, false, err
	}
	// Overload returns budget status instead of queueing without bound (RL-NFR-08).
	unlock := e.lockAdmission(project)
	if err := e.admitCheck(ctx, project); err != nil {
		unlock()
		if opt.IdempotencyKey != "" {
			// A concurrent request with the same key may have been admitted while this one waited.
			if _, gerr := e.Store.GetByKey(ctx, storage.KindCampaign, project, opt.IdempotencyKey); gerr == nil {
				return e.Start(ctx, project, releaseID, opt, by)
			}
		}
		return nil, false, err
	}
	now := domain.Now()
	c := &Campaign{ID: domain.NewID("cmp"), Project: project, Release: rel.ID, State: domain.StateDraft, Verdict: domain.VerdictPending,
		Mode: modeOf(opt), IdempotencyKey: opt.IdempotencyKey, Replay: opt.Replay, Trial: opt.Trial, CreatedBy: by, Attempt: max(opt.attempt, 1), RetryOf: opt.retryOf,
		PolicyID: rel.Resolved.Spec.PolicyRef, History: []Transition{}, CreatedAt: now, UpdatedAt: now}
	rec, err := storage.NewRecord(storage.KindCampaign, project, c.ID, c)
	if err != nil {
		unlock()
		return nil, false, err
	}
	rec.Status, rec.Key, rec.Parent = string(c.State), c.IdempotencyKey, c.Release
	err = e.Store.Put(ctx, rec)
	unlock()
	if err != nil {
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

func sameTrial(a, b *TrialSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Parent == b.Parent && a.Candidate == b.Candidate && slices.Equal(a.Checkpoints, b.Checkpoints)
}

// StartRecoveryTrials starts on-demand recovery trials for one candidate of a finished campaign
// (Master §9 POST /candidates/{id}/recovery-trials, RL-FR-29): a lab campaign on the same release
// that re-runs that candidate and tests recovery at the given checkpoints (default: the
// candidate's default checkpoints). Its result reports the recovery verdicts but never selects a
// candidate and never gates as pass. Checkpoints count completed steps (1..len(actions)).
func (e *Engine) StartRecoveryTrials(ctx context.Context, project, parentID, candidate string, checkpoints []int, idempotencyKey, by string) (*Campaign, error) {
	parent, _, err := e.Get(ctx, project, parentID)
	if err != nil {
		return nil, err
	}
	if !parent.State.Terminal() || parent.ResultDigest == "" {
		return nil, domain.E(domain.CodeConflict, "campaign %s has no final result yet (state %s)", parentID, parent.State)
	}
	if parent.Trial != nil {
		return nil, domain.E(domain.CodeInvalidInput, "campaign %s is itself a recovery-trials run; start trials from the original campaign", parentID)
	}
	res, err := e.Result(ctx, parent)
	if err != nil {
		return nil, err
	}
	var cand *CandidateResult
	for i := range res.Candidates {
		if res.Candidates[i].ID == candidate {
			cand = &res.Candidates[i]
		}
	}
	if cand == nil || len(cand.Actions) == 0 {
		return nil, domain.E(domain.CodeNotFound, "candidate %s not found in campaign %s", candidate, parentID)
	}
	ks := slices.Clone(checkpoints)
	slices.Sort(ks)
	ks = slices.Compact(ks)
	if len(ks) > MaxTrialCheckpoints {
		return nil, domain.E(domain.CodeInvalidInput, "at most %d checkpoints per request", MaxTrialCheckpoints)
	}
	for _, k := range ks {
		if k < 1 || k > len(cand.Actions) {
			return nil, domain.E(domain.CodeInvalidInput, "checkpoint %d is outside 1..%d (completed steps of %s)", k, len(cand.Actions), candidate)
		}
	}
	trial := &TrialSpec{Parent: parentID, Candidate: candidate, Checkpoints: ks, Actions: slices.Clone(cand.Actions)}
	c, _, err := e.Start(ctx, project, parent.Release, Options{Mode: "full", IdempotencyKey: idempotencyKey, Trial: trial}, by)
	if err != nil {
		return nil, err
	}
	_ = e.audit(ctx, project, by, "recovery-trials.start", c.ID+" for "+parentID+"/"+candidate)
	return c, nil
}

func modeOf(o Options) string {
	if o.Mode == "model" {
		return "model"
	}
	return "full"
}

// PolicyResource is the approval resource of a registry policy; the approval is bound to the
// policy file digest the release resolved (RL-FR-26).
func PolicyResource(id string) string { return "policy:" + id }

// policyFor returns the policy a release is decided with. A registry policy is author input that
// a PR can edit, so it applies as written only after a human approved its digest; until then it
// applies with the builtin policy as its floor (it can tighten the rules, never relax them).
// digest is the policy digest bound in the release (Resolved.Inputs.Policy).
func (e *Engine) policyFor(ctx context.Context, project string, reg *releases.Registry, id, digest string) policy.Policy {
	p, ok := reg.Policies[id]
	if !ok {
		return policy.Builtin()
	}
	if digest != "" && e.approved(ctx, project, releases.Approvable{Resource: PolicyResource(id), Digest: digest}) {
		return p
	}
	return p.Floor(policy.Builtin())
}

// CampaignPolicy returns the policy a campaign is decided with: the policy its release snapshot names
// (policyRef), or the builtin policy when the release names none. CI gates use this instead of Builtin.
func (e *Engine) CampaignPolicy(ctx context.Context, c *Campaign) (policy.Policy, error) {
	rel, err := e.GetRelease(ctx, c.Project, c.Release)
	if err != nil {
		return policy.Policy{}, err
	}
	reg, dir, err := e.materialize(ctx, rel)
	if dir != "" {
		defer os.RemoveAll(dir)
	}
	if err != nil {
		return policy.Policy{}, err
	}
	return e.policyFor(ctx, c.Project, reg, rel.Resolved.Spec.PolicyRef, rel.Resolved.Inputs.Policy), nil
}

// CampaignGateInput builds the gate input for a stored campaign result with the campaign's stored policy
// and the recorded forward-only approval (never a caller-supplied flag). Callers may narrow
// ScopeMatches (e.g. an expected spec digest) and then call pol.Decide(in).
func (e *Engine) CampaignGateInput(ctx context.Context, c *Campaign, res *Result) (policy.Policy, policy.GateInput, error) {
	pol, err := e.CampaignPolicy(ctx, c)
	if err != nil {
		return policy.Policy{}, policy.GateInput{}, err
	}
	in := policy.GateInput{Verdict: res.Verdict, SignatureValid: true, ScopeMatches: true}
	if res.SelectedCandidate != nil {
		for _, cr := range res.Candidates {
			if cr.ID == *res.SelectedCandidate {
				for _, rv := range cr.Recovery {
					in.Recovery = append(in.Recovery, rv.Verdict)
				}
			}
		}
	}
	in.ForwardOnlyOK = pol.Recovery.AllowForwardOnly && e.ForwardOnlyApproved(ctx, c.Project, res.Digests["releaseSpec"])
	return pol, in, nil
}

// revalidate moves DRAFT/WAITING_* campaigns to QUEUED, WAITING_* or POLICY_DENIED.
func (e *Engine) revalidate(ctx context.Context, project, id string) (*Campaign, error) {
	c, _, err := e.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	switch {
	case c.State == domain.StateDraft, c.State == domain.StateWaitingApproval, c.State == domain.StateWaitingInput:
	case c.State == domain.StateValidating && e.stale(c):
		// A previous validation crashed or errored mid-way: re-enter VALIDATING idempotently.
	default:
		return c, nil
	}
	if c, err = e.setState(ctx, c, domain.StateValidating, "validate inputs"); err != nil {
		return nil, err
	}
	rel, err := e.GetRelease(ctx, project, c.Release)
	if err != nil {
		if storage.IsNotFound(err) {
			// Permanent: never leave the campaign in VALIDATING for the reaper to retry forever.
			return e.fail(ctx, c, err)
		}
		return nil, err // transient: the reaper revalidates the stale VALIDATING record later
	}
	reg, dir, err := e.materialize(ctx, rel)
	if dir != "" {
		defer os.RemoveAll(dir)
	}
	if err != nil {
		return e.fail(ctx, c, err)
	}
	spec := rel.Resolved.Spec
	pol := e.policyFor(ctx, project, reg, spec.PolicyRef, rel.Resolved.Inputs.Policy)
	if !pol.RuntimeAllowed(spec.Runtime) {
		return e.finish(ctx, c, domain.StatePolicyDenied, domain.VerdictUnsupported, &ErrorInfo{Code: domain.CodePolicyDenied, Message: "runtime " + spec.Runtime + " is not allowed by policy " + pol.ID})
	}
	if err := pol.Validate(); err != nil {
		return e.finish(ctx, c, domain.StatePolicyDenied, domain.VerdictUnsupported, &ErrorInfo{Code: domain.CodePolicyDenied, Message: err.Error()})
	}
	if c.Mode != "model" && !slices.Contains(LabRuntimes, spec.Runtime) {
		return e.finish(ctx, c, domain.StatePolicyDenied, domain.VerdictUnsupported, &ErrorInfo{Code: domain.CodeUnsupported,
			Message: fmt.Sprintf("runtime profile %s has no lab implementation (implemented: %v); run a model-only campaign or use an implemented profile", spec.Runtime, LabRuntimes)})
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
	if e.testHookAfterPending != nil {
		e.testHookAfterPending()
	}
	c, err = e.mutate(ctx, project, id, func(x *Campaign) error {
		x.Budget, x.PolicyID, x.WaitingFor, x.PendingApproval = budget, pol.ID, missing, pending
		x.ConcurrencyLimit = pol.ConcurrentCampaigns()
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch {
	case len(missing) > 0:
		return e.setState(ctx, c, domain.StateWaitingInput, fmt.Sprintf("%d inputs missing", len(missing)))
	case len(pending) > 0:
		if c, err = e.setState(ctx, c, domain.StateWaitingApproval, fmt.Sprintf("%d approvals pending", len(pending))); err != nil {
			return nil, err
		}
		// An approval stored while this campaign was VALIDATING was not seen by that approval's own
		// revalidate (it only lists WAITING_APPROVAL). Re-check now that the state is visible.
		if e.allApproved(ctx, project, pending) {
			return e.revalidate(ctx, project, id)
		}
		return c, nil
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
	return e.failF(ctx, c, err, fence{})
}

func (e *Engine) failF(ctx context.Context, c *Campaign, err error, f fence) (*Campaign, error) {
	code := domain.CodeOf(err)
	if code == "" {
		code = domain.CodeInternal
	}
	verdict := domain.VerdictInconclusive
	if code == domain.CodeInternal {
		verdict = domain.VerdictInfraError
	}
	return e.finishF(ctx, c, domain.StateFailed, verdict, &ErrorInfo{Code: code, Message: err.Error()}, f)
}

func (e *Engine) finish(ctx context.Context, c *Campaign, state domain.CampaignState, v domain.Verdict, ei *ErrorInfo) (*Campaign, error) {
	return e.finishF(ctx, c, state, v, ei, fence{})
}

// finishF is finish fenced to one execution attempt.
func (e *Engine) finishF(ctx context.Context, c *Campaign, state domain.CampaignState, v domain.Verdict, ei *ErrorInfo, f fence) (*Campaign, error) {
	return e.finishWith(ctx, c, state, v, ei, f, false)
}

// finishStale finishes a campaign whose worker is gone (expired lease: cancel, poison, abandoned
// CANCELLING). Nothing an earlier attempt stored is evidence for the final state, so its result,
// summary and bundle link are dropped in the same write (RL-FR-22, RL-FR-26).
func (e *Engine) finishStale(ctx context.Context, c *Campaign, state domain.CampaignState, v domain.Verdict, ei *ErrorInfo) (*Campaign, error) {
	return e.finishWith(ctx, c, state, v, ei, fence{}, true)
}

// dropStaleResult clears the result, summary and bundle link an earlier attempt left on the record.
func dropStaleResult(x *Campaign) {
	x.ResultDigest, x.Summary, x.BundleID = "", nil, ""
}

func (e *Engine) finishWith(ctx context.Context, c *Campaign, state domain.CampaignState, v domain.Verdict, ei *ErrorInfo, f fence, stale bool) (*Campaign, error) {
	// The fence is checked before the terminal shortcut, and finishing an already terminal record is a
	// no-op that neither rewrites it nor emits events or outbox rows.
	out, err := e.mutateWith(ctx, c.Project, c.ID, func(x *Campaign) (effects, error) {
		var fx effects
		if err := f.check(x); err != nil {
			return fx, err
		}
		if x.State.Terminal() {
			return fx, errAlreadyTerminal
		}
		if err := e.transition(ctx, x, state, string(v)); err != nil {
			return fx, err
		}
		x.Verdict, x.Error, x.Lease = v, ei, nil
		if stale {
			dropStaleResult(x)
		}
		if state != domain.StateCompleted {
			// Only a COMPLETED campaign is represented by a bundle (RL-FR-26).
			x.BundleID = ""
		}
		fx.event(x, "finished", map[string]any{"state": state, "verdict": v, "error": ei})
		return fx, fx.outbox(x)
	})
	if errors.Is(err, errAlreadyTerminal) {
		cur, _, gerr := e.Get(ctx, c.Project, c.ID)
		return cur, gerr
	}
	if err != nil {
		return nil, err
	}
	e.releaseSlot(ctx, out.Project, out.ID)
	e.revokeUnlinkedBundle(ctx, out)
	e.Metrics.Finished(out.Project, string(out.State))
	if ratio, ok := wallBudgetUsed(out, domain.Now()); ok {
		e.Metrics.BudgetUsed(metrics.ResourceWallClock, ratio)
	}
	return out, nil
}

// outboxRecord is the notification of a terminal campaign for integrations (CI status, webhooks),
// delivered asynchronously by the outbox dispatcher (DispatchOutbox).
func outboxRecord(c *Campaign) (storage.Record, error) {
	msg := OutboxMessage{Campaign: c.ID, Project: c.Project, Release: c.Release, State: c.State, Verdict: c.Verdict, Attempt: c.Attempt}
	if c.Summary != nil {
		g := c.Summary.Gate
		msg.Gate = &g
	}
	rec, err := storage.NewRecord(storage.KindOutbox, c.Project, domain.NewID("obx"), outboxDoc{Message: msg})
	if err != nil {
		return storage.Record{}, err
	}
	rec.Status = OutboxPending
	rec.Key = c.ID + ":" + string(c.State) + ":" + fmt.Sprint(c.Attempt)
	return rec, nil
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
		// Whatever a dead worker stored (possibly a passing result in PACKAGING) is not evidence for a
		// cancelled campaign.
		return e.finishStale(ctx, c, domain.StateCancelled, domain.VerdictInconclusive, nil)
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
	if c.Replay != nil {
		// A retry runs the imported bundle inputs again: the bundle's signing key must still be trusted
		// now, not only at import (RL-NFR-14, RL-T-02). A replay spec without a recorded key cannot be
		// re-checked and is refused.
		if c.Replay.KeyID == "" || !slices.Contains(e.trustedKeys(), c.Replay.KeyID) {
			return nil, domain.E(domain.CodePolicyDenied, "replay campaign %s: bundle %s signing key %q is not trusted any more (or was not recorded); re-import the bundle with a trusted key",
				c.ID, c.Replay.Bundle, c.Replay.KeyID)
		}
	}
	// Terminal records are immutable: a retry is a new campaign linked to the original. The idempotency
	// key makes repeated retries of the same campaign return the same new campaign (RL-NFR-09), and the
	// replay spec is carried over so a resumed replay still verifies against its bundle.
	// Attempt and RetryOf go into the new campaign's first record: mutating them after Start would race a
	// worker that already claimed it, and would reset the attempt of a campaign that has been requeued since.
	nc, created, err := e.Start(ctx, project, c.Release, Options{Mode: c.Mode, Replay: c.Replay, IdempotencyKey: "retry:" + c.ID,
		attempt: c.Attempt + 1, retryOf: c.ID}, by)
	if err != nil {
		return nil, err
	}
	if created {
		e.event(ctx, nc, "retry-of", map[string]any{"campaign": c.ID})
	}
	return nc, nil
}

// trustedKeys is the configured trust list plus this engine's own signing key.
func (e *Engine) trustedKeys() []string {
	var keys []string
	if e.TrustedKeys != nil {
		keys = append(keys, e.TrustedKeys()...)
	}
	if e.Signer != nil {
		keys = append(keys, e.Signer.VerifyKeyIDs()...)
	}
	return keys
}

// ---------- worker ----------

var claimStates = []domain.CampaignState{domain.StateQueued, domain.StateModeling, domain.StatePlanning, domain.StateProvisioning,
	domain.StateRehearsing, domain.StateRecoveryTesting, domain.StateVerifying, domain.StatePackaging, domain.StateCancelling}

// claim finds a QUEUED campaign (or one whose lease expired mid-run) and leases it. Projects are tried in
// fair order (fewest running campaigns first, then the longest-waiting queue; RL-NFR-08) and each
// project's queue is FIFO by queue entry time. When only is set,
// just that campaign is considered. Per-project maxConcurrentCampaigns is respected (RL-NFR-01): every
// campaign with a live lease counts (also a claimed one still QUEUED before its first stage), and the
// claim reserves a slot in the per-project slot record with compare-and-swap first, so concurrent
// workers cannot together exceed the cap.
func (e *Engine) claim(ctx context.Context, only *string) (*Campaign, error) {
	projects, err := e.Store.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	now := domain.Now()
	queues := make([]*projectQueue, 0, len(projects))
	for _, p := range projects {
		q, err := e.viewProject(ctx, p.ID, now, false)
		if err != nil {
			return nil, err
		}
		queues = append(queues, q)
	}
	// Fair order across projects (RL-NFR-08): fewest running first, then the longest-waiting queue.
	fairOrder(queues)
nextProject:
	for _, q := range queues {
		byState, live := q.byState, q.live
		if e.testHookClaimCounted != nil {
			e.testHookClaimCounted()
		}
		for _, st := range claimStates {
			for _, r := range byState[st] {
				var c Campaign
				if err := r.Decode(&c); err != nil {
					continue
				}
				if only != nil && c.ID != *only {
					continue
				}
				if c.Lease != nil && c.Lease.Until.After(now) {
					continue
				}
				if st == domain.StateCancelling {
					// The cancelling worker is gone: nothing it stored is evidence for the cancelled campaign.
					_, _ = e.finishStale(ctx, &c, domain.StateCancelled, domain.VerdictInconclusive, nil)
					continue
				}
				// A lease released by a graceful shutdown is not a crash; an expired one is, also while the
				// campaign was still QUEUED (the worker died in GetRelease or materialize).
				crashed := c.Lease != nil && !c.Lease.Released
				expired := crashed // a crashed worker's lease ran out (not a graceful release)
				prevWorker := ""
				if c.Lease != nil {
					prevWorker = c.Lease.Worker
				}
				if st != domain.StateQueued && c.Lease == nil {
					crashed = true
				}
				if crashed && c.Crashes+1 >= MaxAttempts {
					// Poison campaign: it lost its worker MaxAttempts times. Fail it instead of requeueing.
					// A result or bundle of an earlier attempt is not evidence for the failed campaign.
					linked := c.BundleID
					if e.transition(ctx, &c, domain.StateFailed, string(domain.VerdictInfraError)) == nil {
						c.Verdict, c.Lease = domain.VerdictInfraError, nil
						c.Error = &ErrorInfo{Code: domain.CodeInternal, Message: fmt.Sprintf("worker lease expired %d times (limit %d, attempt %d); not requeued again", c.Crashes+1, MaxAttempts, c.Attempt)}
						dropStaleResult(&c)
						var fx effects
						fx.event(&c, "finished", map[string]any{"state": c.State, "verdict": c.Verdict, "error": c.Error})
						if fx.outbox(&c) == nil {
							if _, err := e.commit(ctx, &c, r.Version, fx); err == nil {
								if expired {
									e.Metrics.LeaseExpired()
								}
								e.Metrics.Poisoned()
								e.Metrics.Finished(c.Project, string(c.State))
								e.releaseSlot(ctx, c.Project, c.ID)
								if linked != "" {
									_ = e.revokeBundle(ctx, c.Project, linked, fmt.Sprintf("campaign %s failed (%s); this bundle does not represent it", c.ID, c.Verdict))
								}
								e.revokeUnlinkedBundle(ctx, &c)
							}
						}
					}
					continue
				}
				waited := now.Sub(queuedAt(&c))
				if st != domain.StateQueued {
					// The previous worker died: retry the campaign from the start (stages are deterministic).
					c.History = append(c.History, Transition{From: c.State, To: domain.StateRetrying, At: now, Reason: "lease expired"})
					c.History = append(c.History, Transition{From: domain.StateRetrying, To: domain.StateQueued, At: now, Reason: "requeued"})
					c.State = domain.StateQueued
				}
				if st != domain.StateQueued || c.Lease != nil {
					// A re-claim is a new attempt (new fence). The crashed attempt's result, summary and
					// bundle link are dropped: they must never show while the campaign runs again, nor stay
					// on it if the new attempt ends before it stores its own result (RL-FR-22). The bundle is
					// only unlinked: an attempt that reaches the same verdict re-links it (RL-NFR-09), and
					// any other end revokes it.
					c.Attempt++
					if crashed {
						c.Crashes++
					}
					dropStaleResult(&c)
				}
				until := now.Add(e.leaseTTL())
				token, ok, err := e.reserveSlot(ctx, &c, live, until)
				if err != nil || !ok {
					continue // project at its cap, campaign held by another worker (or slot store unavailable)
				}
				c.Lease = &Lease{Worker: e.Worker, Until: until}
				if _, err := e.save(ctx, &c, r.Version); err != nil {
					// Another worker won: free only this reservation, and do not reserve anything else in
					// this project from the listing that is now stale; the next poll re-lists it.
					e.releaseOwnSlot(ctx, c.Project, c.ID, slotHolder{Worker: e.Worker, Attempt: c.Attempt, Token: token})
					continue nextProject
				}
				switch {
				case st == domain.StateQueued && prevWorker == "" && !crashed:
					e.Metrics.LeaseAcquired(metrics.LeaseQueued)
				case crashed:
					e.Metrics.LeaseAcquired(metrics.LeaseRequeueExpired)
				default:
					e.Metrics.LeaseAcquired(metrics.LeaseRequeueReleased)
				}
				if expired {
					e.Metrics.LeaseExpired()
					if prevWorker != e.Worker {
						e.Metrics.LeaseStolen()
					}
				}
				if st == domain.StateQueued {
					e.Metrics.QueueWait(c.Project, waited)
				}
				return &c, nil
			}
		}
	}
	return nil, nil
}

// reap revalidates DRAFT/VALIDATING campaigns left behind by a crashed or failed validation.
func (e *Engine) reap(ctx context.Context) {
	projects, err := e.Store.ListAllProjects(ctx)
	if err != nil {
		return
	}
	for _, p := range projects {
		for _, st := range []domain.CampaignState{domain.StateDraft, domain.StateValidating} {
			recs, _, err := e.Store.List(ctx, storage.KindCampaign, p.ID, storage.ListQuery{Status: string(st), Limit: 50})
			if err != nil {
				continue
			}
			for _, r := range recs {
				var c Campaign
				if r.Decode(&c) == nil && e.stale(&c) {
					_, _ = e.revalidate(ctx, p.ID, c.ID)
				}
			}
		}
	}
}

// heartbeat extends the lease (and the project slot) and propagates cancellation into ctx. Only a lost
// lease (fence conflict, record gone) cancels at once; a transient store error is retried at the next
// tick and cancels the run only once the lease it still holds has actually expired (RL-NFR-10).
func (e *Engine) heartbeat(ctx context.Context, c *Campaign, cancel context.CancelFunc) {
	t := time.NewTicker(e.leaseTTL() / 3)
	defer t.Stop()
	f := fence{worker: e.Worker, attempt: c.Attempt}
	until := domain.Now().Add(e.leaseTTL())
	if c.Lease != nil {
		until = c.Lease.Until
	}
	bg := context.WithoutCancel(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			x, err := e.mutate(bg, c.Project, c.ID, func(x *Campaign) error {
				if f.check(x) != nil {
					return errLeaseLost
				}
				x.Lease.Until = domain.Now().Add(e.leaseTTL())
				return nil
			})
			switch {
			case errors.Is(err, errLeaseLost) || storage.IsNotFound(err):
				if errors.Is(err, errLeaseLost) {
					e.Metrics.LeaseLost()
				}
				cancel()
				return
			case err != nil:
				if !domain.Now().Before(until) {
					cancel()
					return
				}
				continue
			}
			until = x.Lease.Until
			e.extendSlot(bg, x, until)
			if x.CancelRequested {
				cancel()
				return
			}
		}
	}
}

// RunOnce claims and executes one campaign. It reports whether work was found.
func (e *Engine) RunOnce(ctx context.Context) (bool, error) {
	return e.runOnce(ctx, nil)
}

func (e *Engine) runOnce(ctx context.Context, only *string) (bool, error) {
	e.reap(ctx)
	c, err := e.claim(ctx, only)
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
		_, _ = e.DispatchOutbox(ctx)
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
