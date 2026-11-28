// Package app is the authorized service layer shared by REST, MCP and the CLI. Every operation
// resolves the principal from the context and checks project-scoped permissions on the entity.
package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

type App struct {
	Auth   *auth.Service
	Engine *campaign.Engine
	Store  storage.Store
	// RegistryRoots allowlists directories that projects may import registries from.
	RegistryRoots []string
	TrustedKeys   []string
	// ImageID resolves a local image name to its content digest (release pin / drift checks).
	ImageID      func(ctx context.Context, name string) (string, bool)
	LabAvailable func() bool
	Version      string
}

type Project struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	RegistryPath string    `json:"registryPath"`
	CreatedBy    string    `json:"createdBy"`
	CreatedAt    time.Time `json:"createdAt"`
}

var projectID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func (a *App) principal(ctx context.Context) (*auth.Principal, error) {
	p := auth.FromContext(ctx)
	if p == nil {
		return nil, domain.E(domain.CodeUnauthenticated, "authentication required")
	}
	return p, nil
}

func (a *App) authorize(ctx context.Context, project string, act auth.Action) (*auth.Principal, error) {
	p, err := a.principal(ctx)
	if err != nil {
		return nil, err
	}
	return p, a.Auth.Authorize(ctx, p, project, act)
}

func (a *App) allowedRegistry(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", domain.E(domain.CodeInvalidInput, "registry path")
	}
	abs = filepath.Clean(abs)
	for _, root := range a.RegistryRoots {
		r, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		r = filepath.Clean(r)
		if abs == r || strings.HasPrefix(abs, r+string(filepath.Separator)) {
			return abs, nil
		}
	}
	return "", domain.E(domain.CodePolicyDenied, "registry path is outside the configured registry roots")
}

// CreateProject registers a project; the creator becomes its owner.
func (a *App) CreateProject(ctx context.Context, id, name, registryPath string) (*Project, error) {
	p, err := a.principal(ctx)
	if err != nil {
		return nil, err
	}
	if !p.IsHuman() {
		return nil, domain.E(domain.CodePolicyDenied, "service principals cannot create projects")
	}
	if !projectID.MatchString(id) || id == storage.GlobalProject {
		return nil, domain.E(domain.CodeInvalidInput, "invalid project id")
	}
	path, err := a.allowedRegistry(registryPath)
	if err != nil {
		return nil, err
	}
	pr := &Project{ID: id, Name: name, RegistryPath: path, CreatedBy: p.Subject, CreatedAt: domain.Now()}
	rec, err := storage.NewRecord(storage.KindProject, id, id, pr)
	if err != nil {
		return nil, err
	}
	if err := a.Store.Put(ctx, rec); err != nil {
		if storage.IsConflict(err) {
			return nil, domain.E(domain.CodeConflict, "project %s exists", id)
		}
		return nil, err
	}
	if err := a.Auth.SetMember(ctx, auth.Membership{Project: id, Subject: p.Subject, Role: auth.RoleOwner, AddedBy: p.Subject}); err != nil {
		return nil, err
	}
	a.audit(ctx, id, "project.create", id)
	return pr, nil
}

func (a *App) GetProject(ctx context.Context, id string) (*Project, error) {
	if _, err := a.authorize(ctx, id, auth.ActProjectRead); err != nil {
		return nil, err
	}
	rec, err := a.Store.Get(ctx, storage.KindProject, id, id)
	if err != nil {
		return nil, err
	}
	var pr Project
	return &pr, rec.Decode(&pr)
}

func (a *App) ListProjects(ctx context.Context) ([]Project, error) {
	p, err := a.principal(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := a.Auth.ProjectsOf(ctx, p)
	if err != nil {
		return nil, err
	}
	slices.Sort(ids)
	out := []Project{}
	for _, id := range ids {
		if pr, err := a.GetProject(ctx, id); err == nil {
			out = append(out, *pr)
		}
	}
	return out, nil
}

func (a *App) SetMember(ctx context.Context, project, subject string, role auth.Role) error {
	p, err := a.authorize(ctx, project, auth.ActMemberManage)
	if err != nil {
		return err
	}
	if role == auth.RoleOwner {
		if r, _ := a.Auth.RoleOf(ctx, project, p.Subject); r != auth.RoleOwner {
			return domain.E(domain.CodePolicyDenied, "only owners can grant owner")
		}
	}
	a.audit(ctx, project, "member.set", subject+"="+string(role))
	return a.Auth.SetMember(ctx, auth.Membership{Project: project, Subject: subject, Role: role, AddedBy: p.Subject})
}

func (a *App) RemoveMember(ctx context.Context, project, subject string) error {
	if _, err := a.authorize(ctx, project, auth.ActMemberManage); err != nil {
		return err
	}
	a.audit(ctx, project, "member.remove", subject)
	return a.Auth.RemoveMember(ctx, project, subject)
}

func (a *App) ListMembers(ctx context.Context, project string) ([]auth.Membership, error) {
	if _, err := a.authorize(ctx, project, auth.ActProjectRead); err != nil {
		return nil, err
	}
	recs, _, err := a.Store.List(ctx, storage.KindMembership, project, storage.ListQuery{Limit: 500})
	if err != nil {
		return nil, err
	}
	out := []auth.Membership{}
	for _, r := range recs {
		var m auth.Membership
		if r.Decode(&m) == nil {
			out = append(out, m)
		}
	}
	return out, nil
}

// CreateServiceToken issues a project-bound service principal (CI); service principals never approve.
func (a *App) CreateServiceToken(ctx context.Context, project, name string, scopes []string, ttl time.Duration) (string, *auth.Principal, error) {
	p, err := a.authorize(ctx, project, auth.ActMemberManage)
	if err != nil {
		return "", nil, err
	}
	tok, sp, err := a.Auth.CreatePrincipal(ctx, auth.Principal{Kind: "service", Subject: "svc:" + project + ":" + name, Name: name, Project: project, Scopes: scopes}, ttl)
	if err == nil {
		a.audit(ctx, project, "token.create", sp.ID+" by "+p.Subject)
	}
	return tok, sp, err
}

func (a *App) audit(ctx context.Context, project, action, detail string) {
	actor := "anonymous"
	if p := auth.FromContext(ctx); p != nil {
		actor = p.Subject
	}
	rec, err := storage.NewRecord(storage.KindAudit, project, domain.NewID("aud"), map[string]any{"actor": actor, "action": action, "detail": detail, "at": domain.Now()})
	if err == nil {
		_ = a.Store.Put(ctx, rec)
	}
}

func (a *App) Audit(ctx context.Context, project, cursor string) ([]map[string]any, string, error) {
	if _, err := a.authorize(ctx, project, auth.ActAudit); err != nil {
		return nil, "", err
	}
	recs, next, err := a.Store.List(ctx, storage.KindAudit, project, storage.ListQuery{Cursor: cursor, Limit: 200})
	out := []map[string]any{}
	for _, r := range recs {
		var m map[string]any
		if json.Unmarshal(r.Doc, &m) == nil {
			out = append(out, m)
		}
	}
	return out, next, err
}

// ---------- releases ----------

func (a *App) CreateRelease(ctx context.Context, project, specFile string) (*campaign.Release, error) {
	p, err := a.authorize(ctx, project, auth.ActReleaseCreate)
	if err != nil {
		return nil, err
	}
	pr, err := a.GetProject(ctx, project)
	if err != nil {
		return nil, err
	}
	if _, err := releases.SafeRel(specFile); err != nil {
		return nil, err
	}
	var ids func(string) (string, bool)
	if a.ImageID != nil {
		ids = func(n string) (string, bool) { return a.ImageID(ctx, n) }
	}
	rel, err := a.Engine.ImportRelease(ctx, project, pr.RegistryPath, specFile, p.Subject, ids)
	if err == nil {
		a.audit(ctx, project, "release.create", rel.ID)
	}
	return rel, err
}

func (a *App) GetRelease(ctx context.Context, project, id string) (*campaign.Release, error) {
	if _, err := a.authorize(ctx, project, auth.ActReleaseRead); err != nil {
		return nil, err
	}
	return a.Engine.GetRelease(ctx, project, id)
}

func (a *App) ListReleases(ctx context.Context, project, cursor string) ([]campaign.Release, string, error) {
	if _, err := a.authorize(ctx, project, auth.ActReleaseRead); err != nil {
		return nil, "", err
	}
	recs, next, err := a.Store.List(ctx, storage.KindRelease, project, storage.ListQuery{Cursor: cursor, Limit: 100})
	out := []campaign.Release{}
	for _, r := range recs {
		var rel campaign.Release
		if r.Decode(&rel) == nil {
			out = append(out, rel)
		}
	}
	return out, next, err
}

// ApprovableStatus is an approvable resource plus whether it has been approved.
type ApprovableStatus struct {
	releases.Approvable
	Approved bool `json:"approved"`
}

type Validation struct {
	Release     string                  `json:"release"`
	Digest      string                  `json:"digest"`
	Missing     []releases.MissingInput `json:"missing"`
	Excluded    []releases.MissingInput `json:"excluded"`
	Approvables []ApprovableStatus      `json:"approvables"`
	Drift       []string                `json:"drift"`
	Ready       bool                    `json:"ready"`
}

// ValidateRelease re-resolves the registry and reports missing inputs, approvals and drift.
func (a *App) ValidateRelease(ctx context.Context, project, id string) (*Validation, error) {
	rel, err := a.GetRelease(ctx, project, id)
	if err != nil {
		return nil, err
	}
	v := &Validation{Release: id, Digest: rel.Resolved.Digest, Missing: rel.Missing, Excluded: rel.Resolved.Excluded, Drift: []string{}}
	if v.Missing == nil {
		v.Missing = []releases.MissingInput{}
	}
	if v.Excluded == nil {
		v.Excluded = []releases.MissingInput{}
	}
	for _, ap := range rel.Resolved.Approvables {
		_, err := a.Store.GetByKey(ctx, storage.KindApproval, project, ap.Resource+"@"+ap.Digest)
		v.Approvables = append(v.Approvables, ApprovableStatus{ap, err == nil})
	}
	if reg, err := releases.LoadDir(rel.Source); err == nil {
		if spec, ok := reg.Releases[rel.SpecFile]; ok {
			if fresh, _, err := releases.Resolve(spec, reg); err == nil {
				v.Drift = append(v.Drift, releases.Drift(rel.Resolved, fresh)...)
			}
		}
	} else {
		v.Drift = append(v.Drift, "source registry unreadable: "+err.Error())
	}
	v.Ready = len(v.Missing) == 0
	return v, nil
}

// ---------- campaigns ----------

func (a *App) StartCampaign(ctx context.Context, project, release string, opt campaign.Options) (*campaign.Campaign, bool, error) {
	p, err := a.authorize(ctx, project, auth.ActCampaignStart)
	if err != nil {
		return nil, false, err
	}
	if opt.Replay != nil {
		return nil, false, domain.E(domain.CodeInvalidInput, "replays are started from a bundle")
	}
	if _, err := a.Engine.GetRelease(ctx, project, release); err != nil {
		return nil, false, err
	}
	return a.Engine.Start(ctx, project, release, opt, p.Subject)
}

func (a *App) GetCampaign(ctx context.Context, project, id string) (*campaign.Campaign, error) {
	if _, err := a.authorize(ctx, project, auth.ActCampaignRead); err != nil {
		return nil, err
	}
	c, _, err := a.Engine.Get(ctx, project, id)
	return c, err
}

func (a *App) ListCampaigns(ctx context.Context, project, status, cursor string) ([]campaign.Campaign, string, error) {
	if _, err := a.authorize(ctx, project, auth.ActCampaignRead); err != nil {
		return nil, "", err
	}
	recs, next, err := a.Store.List(ctx, storage.KindCampaign, project, storage.ListQuery{Status: status, Cursor: cursor, Limit: 100})
	out := []campaign.Campaign{}
	for _, r := range recs {
		var c campaign.Campaign
		if r.Decode(&c) == nil {
			out = append(out, c)
		}
	}
	return out, next, err
}

func (a *App) Cancel(ctx context.Context, project, id string) (*campaign.Campaign, error) {
	p, err := a.authorize(ctx, project, auth.ActCampaignCancel)
	if err != nil {
		return nil, err
	}
	c, _, err := a.Engine.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if c.State == domain.StateCancelled || c.State == domain.StateCancelling {
		return c, nil // idempotent
	}
	return a.Engine.Cancel(ctx, project, id, p.Subject)
}

// Resume re-validates a waiting campaign, or retries a failed one as a new attempt.
func (a *App) Resume(ctx context.Context, project, id string) (*campaign.Campaign, error) {
	p, err := a.authorize(ctx, project, auth.ActCampaignStart)
	if err != nil {
		return nil, err
	}
	c, _, err := a.Engine.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if c.State == domain.StateFailed || c.State == domain.StateBudgetExhausted {
		return a.Engine.Retry(ctx, project, id, p.Subject)
	}
	if c.State == domain.StateWaitingInput || c.State == domain.StateWaitingApproval {
		a.audit(ctx, project, "campaign.resume", id)
		return a.Engine.Revalidate(ctx, project, id)
	}
	return c, nil
}

// Approve records an approval. Only authenticated humans with the reviewer permission approve;
// a free-text request from an agent is never an approval.
func (a *App) Approve(ctx context.Context, project, campaignID, resource, digest, comment string) (*campaign.Campaign, error) {
	p, err := a.authorize(ctx, project, auth.ActApprove)
	if err != nil {
		return nil, err
	}
	if !p.IsHuman() {
		return nil, domain.E(domain.CodePolicyDenied, "approvals require an authenticated human reviewer")
	}
	c, _, err := a.Engine.Get(ctx, project, campaignID)
	if err != nil {
		return nil, err
	}
	rel, err := a.Engine.GetRelease(ctx, project, c.Release)
	if err != nil {
		return nil, err
	}
	known := false
	for _, ap := range rel.Resolved.Approvables {
		if ap.Resource == resource && ap.Digest == digest {
			known = true
		}
	}
	if !known {
		return nil, domain.E(domain.CodeInvalidInput, "resource %s@%s is not part of this release", resource, digest)
	}
	if err := a.Engine.Approve(ctx, project, resource, digest, p.Subject, comment); err != nil {
		return nil, err
	}
	c, _, err = a.Engine.Get(ctx, project, campaignID)
	return c, err
}

func (a *App) Events(ctx context.Context, project, id string, after int64, limit int) ([]storage.Event, error) {
	if _, err := a.authorize(ctx, project, auth.ActCampaignRead); err != nil {
		return nil, err
	}
	if _, _, err := a.Engine.Get(ctx, project, id); err != nil {
		return nil, err
	}
	return a.Store.Events(ctx, project, id, after, limit)
}

func (a *App) Result(ctx context.Context, project, id string) (*campaign.Result, error) {
	if _, err := a.authorize(ctx, project, auth.ActEvidenceRead); err != nil {
		return nil, err
	}
	c, _, err := a.Engine.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	return a.Engine.Result(ctx, c)
}

// Graph returns the stored planner output (state graph, counterexamples, proof scope).
func (a *App) Graph(ctx context.Context, project, id string) (json.RawMessage, error) {
	if _, err := a.authorize(ctx, project, auth.ActEvidenceRead); err != nil {
		return nil, err
	}
	c, _, err := a.Engine.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if c.PlanDigest == "" {
		return nil, domain.E(domain.CodeNotFound, "no plan yet")
	}
	return storage.ReadAll(ctx, a.Engine.CAS, c.PlanDigest)
}

// Evidence returns a stored trace by digest, only if the campaign references it.
func (a *App) Evidence(ctx context.Context, project, campaignID, digest string) (json.RawMessage, error) {
	res, err := a.Result(ctx, project, campaignID)
	if err != nil {
		return nil, err
	}
	for _, c := range res.Candidates {
		for _, r := range c.Runs {
			if r.TraceRef == digest {
				return storage.ReadAll(ctx, a.Engine.CAS, digest)
			}
		}
	}
	return nil, domain.E(domain.CodeNotFound, "evidence not found")
}

// ---------- bundles ----------

func (a *App) GetBundle(ctx context.Context, project, id string, download bool) (*campaign.BundleRecord, []byte, error) {
	act := auth.ActEvidenceRead
	if download {
		act = auth.ActBundleDownload
	}
	if _, err := a.authorize(ctx, project, act); err != nil {
		return nil, nil, err
	}
	br, b, err := a.Engine.Bundle(ctx, project, id)
	if err != nil {
		return nil, nil, err
	}
	if !download {
		b = nil
	}
	return br, b, nil
}

func (a *App) trusted() []string {
	keys := slices.Clone(a.TrustedKeys)
	if a.Engine.Signer != nil {
		keys = append(keys, bundle.KeyID(a.Engine.Signer.Pub))
	}
	return keys
}

// InspectBundle verifies uploaded bytes; nothing is executed.
func (a *App) InspectBundle(ctx context.Context, project string, data []byte) (*bundle.Report, error) {
	if _, err := a.authorize(ctx, project, auth.ActEvidenceRead); err != nil {
		return nil, err
	}
	return bundle.Inspect(data, a.trusted(), domain.Now()), nil
}

// Replay starts a fresh campaign from a stored or uploaded bundle (no model needed).
func (a *App) Replay(ctx context.Context, project string, data []byte) (*campaign.Campaign, *bundle.Report, error) {
	p, err := a.authorize(ctx, project, auth.ActReplay)
	if err != nil {
		return nil, nil, err
	}
	rel, spec, rep, err := a.Engine.ImportBundleForReplay(ctx, project, data, a.trusted(), p.Subject)
	if err != nil {
		return nil, rep, err
	}
	if !rep.Trusted {
		return nil, rep, domain.E(domain.CodePolicyDenied, "bundle signing key %s is not trusted", rep.KeyID)
	}
	c, _, err := a.Engine.Start(ctx, project, rel.ID, campaign.Options{Replay: spec}, p.Subject)
	return c, rep, err
}

func (a *App) ReplayStored(ctx context.Context, project, bundleID string) (*campaign.Campaign, *bundle.Report, error) {
	if _, err := a.authorize(ctx, project, auth.ActReplay); err != nil {
		return nil, nil, err
	}
	_, b, err := a.Engine.Bundle(ctx, project, bundleID)
	if err != nil {
		return nil, nil, err
	}
	return a.Replay(ctx, project, b)
}

// Capabilities reports what this server can do (no secrets).
func (a *App) Capabilities(ctx context.Context) map[string]any {
	lab := false
	if a.LabAvailable != nil {
		lab = a.LabAvailable()
	}
	return map[string]any{
		"apiVersion": "v1", "version": a.Version, "labRuntime": lab,
		"runtimes":        []string{"compose-pg"},
		"plannedRuntimes": map[string]string{"kind-pg": "manifest generation and lab-context guard only", "compose-pg-rabbitmq": "channel actions are modeled; lab broker adapter not shipped"},
		"ai":              map[string]string{"provider": "off", "note": "AI assistance is optional and never decides verdicts"},
		"deploy":          false,
		"exitCodes":       map[string]int{"ok": 0, "policy": 2, "unsafe": 3, "inconclusive": 4, "infra": 5},
		"maxUpload":       bundle.MaxBundleBytes,
		"verdicts":        []string{"TESTED_PASS", "MODEL_ONLY", "MODEL_UNSAFE", "OBSERVED_UNSAFE", "NO_TESTED_PLAN", "INCONCLUSIVE", "UNSUPPORTED", "INFRA_ERROR"},
	}
}
