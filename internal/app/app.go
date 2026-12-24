// Package app is the authorized service layer shared by REST, MCP and the CLI. Every operation
// resolves the principal from the context and checks project-scoped permissions on the entity.
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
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
	// LabRuntime names the lab runtime implementation of this plane ("docker" or "kube"; RL-FR-35).
	LabRuntime string
	Version    string
	// Log receives server-side details that are not returned to clients (nil: slog.Default()).
	Log *slog.Logger
	// memberMu serialises membership changes in this process (owner-set invariant, RL-FR-35).
	memberMu sync.Mutex
}

func (a *App) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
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

// ownerGuard enforces the owner rules for a membership change (RL-FR-35): only owners grant,
// change or remove owner membership, and the last owner can neither be demoted nor removed.
// It reports whether the change demotes or removes an owner (the caller re-checks after writing).
// A store error while reading a role fails the change closed; it is never read as "not an owner".
func (a *App) ownerGuard(ctx context.Context, project string, caller *auth.Principal, subject string, newRole auth.Role, removing bool) (bool, error) {
	cur, err := a.Auth.RoleOf(ctx, project, subject)
	if err != nil && !storage.IsNotFound(err) {
		return false, err
	}
	targetIsOwner := err == nil && cur == auth.RoleOwner
	if newRole == auth.RoleOwner || targetIsOwner {
		r, err := a.Auth.RoleOf(ctx, project, caller.Subject)
		if err != nil && !storage.IsNotFound(err) {
			return false, err
		}
		if r != auth.RoleOwner {
			return false, domain.E(domain.CodePolicyDenied, "only owners can grant, change or remove owner membership")
		}
	}
	demotesOwner := targetIsOwner && (removing || newRole != auth.RoleOwner)
	if demotesOwner {
		owners, _, err := a.Store.List(ctx, storage.KindMembership, project, storage.ListQuery{Status: string(auth.RoleOwner), Limit: 2})
		if err != nil {
			return false, err
		}
		if len(owners) < 2 {
			return false, lastOwnerErr()
		}
	}
	return demotesOwner, nil
}

func lastOwnerErr() error {
	return domain.E(domain.CodeConflict, "a project must keep at least one owner; add another owner first")
}

// changeMembership runs a guarded membership write. Membership changes are serialised in this
// process, and a write that demotes or removes an owner is re-checked afterwards: if no owner is
// left (a concurrent change from another process won the race), the write is undone and the change
// fails with CONFLICT. The owner set therefore never ends empty (RL-FR-35).
func (a *App) changeMembership(ctx context.Context, project string, caller *auth.Principal, subject string, newRole auth.Role, removing bool, write func() error) error {
	a.memberMu.Lock()
	defer a.memberMu.Unlock()
	demotesOwner, err := a.ownerGuard(ctx, project, caller, subject, newRole, removing)
	if err != nil {
		return err
	}
	var prev auth.Membership
	if demotesOwner {
		rec, err := a.Store.GetByKey(ctx, storage.KindMembership, project, subject)
		if err != nil {
			return err
		}
		if err := rec.Decode(&prev); err != nil {
			return err
		}
	}
	if err := write(); err != nil {
		return err
	}
	if !demotesOwner {
		return nil
	}
	owners, _, err := a.Store.List(ctx, storage.KindMembership, project, storage.ListQuery{Status: string(auth.RoleOwner), Limit: 1})
	if err == nil && len(owners) > 0 {
		return nil
	}
	prev.Role = auth.RoleOwner
	if rerr := a.Auth.SetMember(ctx, prev); rerr != nil {
		a.log().Error("owner membership rollback failed", "project", project, "subject", subject, "err", rerr)
	}
	if err != nil {
		return err
	}
	return lastOwnerErr()
}

func (a *App) SetMember(ctx context.Context, project, subject string, role auth.Role) error {
	p, err := a.authorize(ctx, project, auth.ActMemberManage)
	if err != nil {
		return err
	}
	if !auth.ValidRole(role) {
		return domain.E(domain.CodeInvalidInput, "invalid role %q", role)
	}
	err = a.changeMembership(ctx, project, p, subject, role, false, func() error {
		return a.Auth.SetMember(ctx, auth.Membership{Project: project, Subject: subject, Role: role, AddedBy: p.Subject})
	})
	if err != nil {
		return err
	}
	a.audit(ctx, project, "member.set", subject+"="+string(role))
	return nil
}

func (a *App) RemoveMember(ctx context.Context, project, subject string) error {
	p, err := a.authorize(ctx, project, auth.ActMemberManage)
	if err != nil {
		return err
	}
	err = a.changeMembership(ctx, project, p, subject, "", true, func() error {
		return a.Auth.RemoveMember(ctx, project, subject)
	})
	if err != nil {
		return err
	}
	a.audit(ctx, project, "member.remove", subject)
	return nil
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

// ListServiceTokens lists the project's service principals (no token material; RL-FR-01).
func (a *App) ListServiceTokens(ctx context.Context, project string) ([]auth.Principal, error) {
	if _, err := a.authorize(ctx, project, auth.ActMemberManage); err != nil {
		return nil, err
	}
	return a.Auth.ServicePrincipals(ctx, project)
}

// RevokeServiceToken revokes a service principal bound to this project (RL-FR-01). It takes
// effect on the next authorization, including open SSE streams and downloads. Idempotent.
func (a *App) RevokeServiceToken(ctx context.Context, project, principalID string) error {
	p, err := a.authorize(ctx, project, auth.ActMemberManage)
	if err != nil {
		return err
	}
	sp, err := a.Auth.GetPrincipal(ctx, principalID)
	if err != nil || sp.Kind != "service" || sp.Project != project {
		return domain.E(domain.CodeNotFound, "service token %s not found in project %s", principalID, project)
	}
	if !sp.Revoked {
		if err := a.Auth.Revoke(ctx, principalID); err != nil {
			return err
		}
	}
	a.audit(ctx, project, "token.revoke", principalID+" by "+p.Subject)
	return nil
}

// MaxTokenRotationGrace bounds how long a rotated service token keeps working (RL-FR-01).
const MaxTokenRotationGrace = 7 * 24 * time.Hour

// RotateServiceToken replaces a service token (RL-FR-01, §17.3 rotate secrets): a new token with
// the same name, scopes and lifetime is issued (shown once) and the old one is revoked at once
// (grace 0) or expires after the grace window, never later than its own expiry. Revoked or
// expired tokens are not rotated (create a new token instead).
func (a *App) RotateServiceToken(ctx context.Context, project, principalID string, grace time.Duration) (string, *auth.Principal, error) {
	p, err := a.authorize(ctx, project, auth.ActMemberManage)
	if err != nil {
		return "", nil, err
	}
	sp, err := a.Auth.GetPrincipal(ctx, principalID)
	if err != nil || sp.Kind != "service" || sp.Project != project {
		return "", nil, domain.E(domain.CodeNotFound, "service token %s not found in project %s", principalID, project)
	}
	if grace < 0 || grace > MaxTokenRotationGrace {
		return "", nil, domain.E(domain.CodeInvalidInput, "grace must be between 0 and %s", MaxTokenRotationGrace)
	}
	now := domain.Now()
	if sp.Revoked || (sp.ExpiresAt != nil && now.After(*sp.ExpiresAt)) {
		return "", nil, domain.E(domain.CodeConflict, "service token %s is revoked or expired; create a new token instead", principalID)
	}
	ttl := 30 * 24 * time.Hour
	if sp.ExpiresAt != nil && sp.ExpiresAt.After(sp.CreatedAt) {
		ttl = sp.ExpiresAt.Sub(sp.CreatedAt)
	}
	tok, np, err := a.Auth.CreatePrincipal(ctx, auth.Principal{Kind: "service", Subject: sp.Subject, Name: sp.Name, Project: project, Scopes: sp.Scopes}, ttl)
	if err != nil {
		return "", nil, err
	}
	if grace == 0 {
		err = a.Auth.Revoke(ctx, principalID)
	} else {
		err = a.Auth.ExpireBy(ctx, principalID, now.Add(grace))
	}
	if err != nil {
		// The new token exists but the old one is unchanged: revoke the new one so a failed
		// rotation never leaves two tokens without the caller knowing.
		_ = a.Auth.Revoke(ctx, np.ID)
		return "", nil, err
	}
	a.audit(ctx, project, "token.rotate", fmt.Sprintf("%s -> %s by %s (grace %s)", principalID, np.ID, p.Subject, grace))
	return tok, np, nil
}

// userTokenCaller returns the caller for user-token management: an authenticated human whose
// token is still valid. Service principals never manage user tokens (RL-FR-01).
func (a *App) userTokenCaller(ctx context.Context) (*auth.Principal, error) {
	p, err := a.principal(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.Auth.Current(ctx, p); err != nil {
		return nil, err
	}
	if !p.IsHuman() {
		return nil, domain.E(domain.CodePolicyDenied, "service principals cannot manage user tokens")
	}
	return p, nil
}

// ListUserTokens lists user (global) tokens without token material: the caller's own tokens, or
// every user token for an installation admin (bootstrap principal) (RL-FR-01).
func (a *App) ListUserTokens(ctx context.Context) ([]auth.Principal, error) {
	p, err := a.userTokenCaller(ctx)
	if err != nil {
		return nil, err
	}
	subject := p.Subject
	if p.Bootstrap {
		subject = ""
	}
	return a.Auth.UserPrincipals(ctx, subject)
}

// RevokeUserToken revokes a user (global) token such as the bootstrap admin token. A user revokes
// its own tokens; an installation admin revokes any user token. Tokens the caller may not manage
// are reported as not found. It applies on the next authorization, including open streams and
// downloads, and is idempotent (RL-FR-01).
func (a *App) RevokeUserToken(ctx context.Context, principalID string) error {
	p, err := a.userTokenCaller(ctx)
	if err != nil {
		return err
	}
	up, err := a.Auth.GetPrincipal(ctx, principalID)
	if err != nil && !storage.IsNotFound(err) {
		return err
	}
	if err != nil || up.Kind != "user" || (!p.Bootstrap && up.Subject != p.Subject) {
		return domain.E(domain.CodeNotFound, "user token %s not found", principalID)
	}
	if !up.Revoked {
		if err := a.Auth.Revoke(ctx, principalID); err != nil {
			return err
		}
	}
	a.audit(ctx, storage.GlobalProject, "user-token.revoke", principalID+" by "+p.Subject)
	return nil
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
	if IsReplayRelease(rel) {
		// There is no live source directory: re-resolve the stored snapshot instead, which checks
		// that the imported inputs still resolve to the recorded release (RL-FR-27, RL-NFR-14).
		v.Drift = append(v.Drift, "source unavailable: release was imported from a replay bundle; registry drift is not checked")
		reg, dir, err := a.Engine.MaterializeRelease(ctx, rel)
		if dir != "" {
			defer os.RemoveAll(dir)
		}
		if err != nil {
			a.log().Warn("replay release snapshot unreadable", "project", project, "release", id, "err", err)
			v.Drift = append(v.Drift, "release snapshot could not be re-resolved ("+string(codeOr(err))+")")
		} else if spec, ok := reg.Releases[rel.SpecFile]; !ok {
			v.Drift = append(v.Drift, "release snapshot no longer lists its release spec")
		} else if fresh, _, err := releases.Resolve(spec, reg); err != nil {
			v.Drift = append(v.Drift, "release snapshot could not be re-resolved ("+string(codeOr(err))+")")
		} else {
			v.Drift = append(v.Drift, releases.Drift(rel.Resolved, fresh)...)
		}
	} else if reg, err := releases.LoadDir(rel.Source); err == nil {
		if spec, ok := reg.Releases[rel.SpecFile]; ok {
			if fresh, _, err := releases.Resolve(spec, reg); err == nil {
				v.Drift = append(v.Drift, releases.Drift(rel.Resolved, fresh)...)
			}
		}
	} else {
		// The raw error names server paths (RL-NFR-01): log it, return a fixed message.
		code := domain.CodeOf(err)
		if code == "" {
			code = domain.CodeInternal
		}
		a.log().Warn("source registry unreadable", "project", project, "release", id, "err", err)
		v.Drift = append(v.Drift, "source registry unreadable ("+string(code)+")")
	}
	v.Ready = len(v.Missing) == 0
	return v, nil
}

// legacyReplaySourcePrefix marks replay releases whose Source is a plain "bundle:<id>" marker.
const legacyReplaySourcePrefix = "bundle:"

// IsReplayRelease reports whether a release was imported from a replay bundle. Such releases are
// started only through Replay (after the bundle's signing key was checked), never directly.
// It accepts the engine's marker (campaign.Release.IsReplay: ReplaySourcePrefix and old rl-replay-*
// temp dirs) and the plain "bundle:<id>" marker, so a marker change cannot silently re-open the
// direct-start route (RL-FR-27).
func IsReplayRelease(rel *campaign.Release) bool {
	if rel == nil {
		return false
	}
	return rel.IsReplay() || strings.HasPrefix(rel.Source, legacyReplaySourcePrefix)
}

func codeOr(err error) domain.Code {
	if c := domain.CodeOf(err); c != "" {
		return c
	}
	return domain.CodeInternal
}

// ---------- policies and sources (§9) ----------

// PolicyInfo is a policy visible to a project: the registry's policy files plus the builtin
// default. Policies are edited in the project registry (reviewed source of truth), not via API.
type PolicyInfo struct {
	ID     string        `json:"id"`
	Source string        `json:"source"` // registry | builtin
	Path   string        `json:"path,omitempty"`
	Digest string        `json:"digest,omitempty"`
	Policy policy.Policy `json:"policy"`
}

func (a *App) registry(ctx context.Context, project string, act auth.Action) (*releases.Registry, error) {
	if _, err := a.authorize(ctx, project, act); err != nil {
		return nil, err
	}
	pr, err := a.GetProject(ctx, project)
	if err != nil {
		return nil, err
	}
	reg, err := releases.LoadDir(pr.RegistryPath)
	if err != nil {
		a.log().Warn("project registry unreadable", "project", project, "err", err)
		code := domain.CodeOf(err)
		if code == "" || code == domain.CodeInternal {
			return nil, domain.E(domain.CodeInternal, "project registry unreadable")
		}
		return nil, domain.E(code, "project registry unreadable (%s)", code)
	}
	return reg, nil
}

// ListPolicies returns the policies a project's releases can reference (RL-FR-29).
func (a *App) ListPolicies(ctx context.Context, project string) ([]PolicyInfo, error) {
	reg, err := a.registry(ctx, project, auth.ActProjectRead)
	if err != nil {
		return nil, err
	}
	out := []PolicyInfo{}
	for id, pol := range reg.Policies {
		pi := PolicyInfo{ID: id, Source: "registry", Path: reg.PolicyPath[id], Policy: pol}
		if f, ok := reg.Files[pi.Path]; ok {
			pi.Digest = f.Digest
		}
		out = append(out, pi)
	}
	if b := policy.Builtin(); reg.Policies[b.ID].ID == "" {
		out = append(out, PolicyInfo{ID: b.ID, Source: "builtin", Policy: b})
	}
	slices.SortFunc(out, func(x, y PolicyInfo) int { return strings.Compare(x.ID, y.ID) })
	return out, nil
}

// ListSources returns the source trees the project registry declares (registry-relative paths).
func (a *App) ListSources(ctx context.Context, project string) ([]releases.SourceDecl, error) {
	reg, err := a.registry(ctx, project, auth.ActProjectRead)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(reg.Project.Sources)
	if out == nil {
		out = []releases.SourceDecl{}
	}
	return out, nil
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
	if opt.Trial != nil {
		return nil, false, domain.E(domain.CodeInvalidInput, "recovery trials are started from a candidate of a finished campaign")
	}
	rel, err := a.Engine.GetRelease(ctx, project, release)
	if err != nil {
		return nil, false, err
	}
	if IsReplayRelease(rel) {
		return nil, false, domain.E(domain.CodePolicyDenied, "release %s was imported from a replay bundle; start it by replaying the bundle", release)
	}
	return a.Engine.Start(ctx, project, release, opt, p.Subject)
}

// StartRecoveryTrials starts on-demand recovery trials for a candidate of a finished campaign
// (RL-FR-29). It needs the same permission as starting a campaign; trials of a release imported
// from a replay bundle are refused like any direct start of such a release.
func (a *App) StartRecoveryTrials(ctx context.Context, project, campaignID, candidate string, checkpoints []int, idempotencyKey string) (*campaign.Campaign, bool, error) {
	p, err := a.authorize(ctx, project, auth.ActCampaignStart)
	if err != nil {
		return nil, false, err
	}
	parent, _, err := a.Engine.Get(ctx, project, campaignID)
	if err != nil {
		return nil, false, err
	}
	rel, err := a.Engine.GetRelease(ctx, project, parent.Release)
	if err != nil {
		return nil, false, err
	}
	if IsReplayRelease(rel) {
		return nil, false, domain.E(domain.CodePolicyDenied, "campaign %s ran a release imported from a replay bundle; replay the bundle instead", campaignID)
	}
	if idempotencyKey != "" {
		if r, err := a.Store.GetByKey(ctx, storage.KindCampaign, project, idempotencyKey); err == nil {
			var c campaign.Campaign
			if err := r.Decode(&c); err != nil {
				return nil, false, err
			}
			if c.Trial == nil || c.Trial.Parent != campaignID || c.Trial.Candidate != candidate {
				return nil, false, domain.E(domain.CodeConflict, "idempotency key reused with different parameters")
			}
			return &c, false, nil
		}
	}
	c, err := a.Engine.StartRecoveryTrials(ctx, project, campaignID, candidate, checkpoints, idempotencyKey, p.Subject)
	return c, err == nil, err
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

// DeleteArtifacts deletes the evidence of a finished campaign (RL-FR-34). It needs project
// administration and a reason; the deletion is audited and the campaign's metadata stays.
func (a *App) DeleteArtifacts(ctx context.Context, project, id, reason string) (*campaign.Campaign, error) {
	p, err := a.authorize(ctx, project, auth.ActProjectAdmin)
	if err != nil {
		return nil, err
	}
	if err := retentionReason(reason); err != nil {
		return nil, err
	}
	return a.Engine.DeleteArtifacts(ctx, project, id, p.Subject, reason)
}

// SetLegalHold places or releases a legal hold on a campaign's artifacts (RL-FR-34). It needs
// project administration and a reason, and is audited.
func (a *App) SetLegalHold(ctx context.Context, project, id string, hold bool, reason string) (*campaign.Campaign, error) {
	p, err := a.authorize(ctx, project, auth.ActProjectAdmin)
	if err != nil {
		return nil, err
	}
	if err := retentionReason(reason); err != nil {
		return nil, err
	}
	return a.Engine.SetLegalHold(ctx, project, id, hold, p.Subject, reason)
}

func retentionReason(reason string) error {
	if strings.TrimSpace(reason) == "" || len(reason) > 500 {
		return domain.E(domain.CodeInvalidInput, "a reason of 1..500 characters is required")
	}
	return nil
}

// Retry re-runs a failed, budget-exhausted or INFRA_ERROR campaign as a new attempt with the same
// inputs (campaign.Engine.Retry); anything else is a conflict.
func (a *App) Retry(ctx context.Context, project, id string) (*campaign.Campaign, error) {
	p, err := a.authorize(ctx, project, auth.ActCampaignStart)
	if err != nil {
		return nil, err
	}
	if _, _, err := a.Engine.Get(ctx, project, id); err != nil {
		return nil, err
	}
	a.audit(ctx, project, "campaign.retry", id)
	return a.Engine.Retry(ctx, project, id, p.Subject)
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
	res, err := a.Engine.Result(ctx, c)
	if err != nil {
		return nil, err
	}
	liveResult(c, res)
	return res, nil
}

// liveResult makes a stored result reflect the live campaign: it carries the current state and
// verdict, and a stored passing gate stays passing only for a COMPLETED TESTED_PASS campaign
// (policy.CampaignGate). Every surface that reads results (REST /results and /gate, CLI gate and
// report, MCP, web) therefore sees the same strict decision (RL-FR-22, RL-FR-26, RL-FR-28).
func liveResult(c *campaign.Campaign, res *campaign.Result) {
	res.State, res.Verdict = c.State, c.Verdict
	passed, code := policy.CampaignGate(c.State, c.Verdict, &res.Gate)
	if res.Gate.Passed && !passed {
		mode := res.Gate.Mode
		if mode == "" {
			mode = "strict"
		}
		res.Gate = policy.GateDecision{Passed: false, ExitCode: code, Mode: mode, Outcome: "CAMPAIGN_NOT_PASSED",
			Reason: fmt.Sprintf("the stored gate passed but the campaign is %s with verdict %s; only a COMPLETED TESTED_PASS campaign passes", c.State, c.Verdict)}
	}
}

// GateStatus is the strict gate of a campaign as every surface reports it (RL-FR-22, RL-FR-28).
type GateStatus struct {
	State             domain.CampaignState `json:"state"`
	Verdict           domain.Verdict       `json:"verdict"`
	Passed            bool                 `json:"passed"`
	ExitCode          int                  `json:"exitCode"`
	Gate              policy.GateDecision  `json:"gate"`
	SelectedCandidate *string              `json:"selectedCandidate"`
	ResultVersion     string               `json:"resultVersion,omitempty"`
}

// Gate returns the strict gate of a campaign. A campaign without a stored result never passes.
func (a *App) Gate(ctx context.Context, project, id string) (*GateStatus, error) {
	if _, err := a.authorize(ctx, project, auth.ActEvidenceRead); err != nil {
		return nil, err
	}
	c, _, err := a.Engine.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	g := &GateStatus{State: c.State, Verdict: c.Verdict}
	if c.ResultDigest == "" {
		g.Passed, g.ExitCode = policy.CampaignGate(c.State, c.Verdict, nil)
		g.Gate = policy.GateDecision{}.FailClosed()
		g.Gate.ExitCode = g.ExitCode
		return g, nil
	}
	res, err := a.Engine.Result(ctx, c)
	if err != nil {
		return nil, err
	}
	liveResult(c, res)
	g.Gate, g.SelectedCandidate, g.ResultVersion = res.Gate, res.SelectedCandidate, res.ResultVersion
	g.Passed, g.ExitCode = policy.CampaignGate(c.State, c.Verdict, &res.Gate)
	return g, nil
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

// bundleRevocation looks up the store's revocation record for an inspected bundle, so revocation
// cannot be bypassed by re-uploading the bytes of a revoked bundle (RL-FR-26, RL-FR-27). It looks in
// the caller's project and, for bundles signed by this server's own key, in the project the signed
// manifest names. It returns the reason, or "" when the bundle is not known to be revoked. Callers
// have already been authorized for project.
func (a *App) bundleRevocation(ctx context.Context, project string, rep *bundle.Report) (string, error) {
	if a.Store == nil || rep == nil || rep.Manifest == nil || rep.Manifest.BundleID == "" {
		return "", nil
	}
	projects := []string{project}
	if a.Engine.Signer != nil && rep.SignatureValid && a.Engine.Signer.Owns(rep.KeyID) &&
		rep.Manifest.Project != "" && rep.Manifest.Project != project {
		projects = append(projects, rep.Manifest.Project)
	}
	for _, p := range projects {
		rec, err := a.Store.Get(ctx, storage.KindBundle, p, rep.Manifest.BundleID)
		if storage.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("revocation lookup for bundle %s failed: %w", rep.Manifest.BundleID, err)
		}
		var br campaign.BundleRecord
		if err := rec.Decode(&br); err != nil {
			return "", fmt.Errorf("revocation record for bundle %s is unreadable: %w", rep.Manifest.BundleID, err)
		}
		if br.Revoked != "" {
			return br.Revoked, nil
		}
	}
	return "", nil
}

// markUnchecked records that revocation could not be checked: the bundle is then neither valid nor
// trusted (fail closed, RL-FR-26, RL-FR-27).
func markUnchecked(rep *bundle.Report, err error) {
	rep.Valid, rep.Trusted = false, false
	rep.Problems = append(rep.Problems, "bundle revocation could not be checked: "+err.Error())
}

// markRevoked records a revocation in an inspection report: a revoked bundle is never reported as
// valid or trusted (RL-FR-26).
func markRevoked(rep *bundle.Report, reason string) {
	rep.Valid, rep.Trusted = false, false
	rep.Problems = append(rep.Problems, fmt.Sprintf("bundle %s is revoked: %s", rep.Manifest.BundleID, reason))
}

func (a *App) trusted() []string {
	keys := slices.Clone(a.TrustedKeys)
	if a.Engine.Signer != nil {
		keys = append(keys, a.Engine.Signer.VerifyKeyIDs()...)
	}
	return keys
}

// InspectBundle verifies uploaded bytes; nothing is executed.
func (a *App) InspectBundle(ctx context.Context, project string, data []byte) (*bundle.Report, error) {
	if _, err := a.authorize(ctx, project, auth.ActEvidenceRead); err != nil {
		return nil, err
	}
	rep := bundle.Inspect(data, a.trusted(), domain.Now())
	reason, err := a.bundleRevocation(ctx, project, rep)
	switch {
	case err != nil:
		markUnchecked(rep, err)
	case reason != "":
		markRevoked(rep, reason)
	}
	return rep, nil
}

// Replay starts a fresh campaign from a stored or uploaded bundle (no model needed).
func (a *App) Replay(ctx context.Context, project string, data []byte) (*campaign.Campaign, *bundle.Report, error) {
	p, err := a.authorize(ctx, project, auth.ActReplay)
	if err != nil {
		return nil, nil, err
	}
	// Verify and check trust before any side effect: an untrusted (e.g. self-signed) bundle must
	// not leave a release record behind (RL-FR-27, SD-11).
	trusted := a.trusted()
	pre := bundle.Inspect(data, trusted, domain.Now())
	reason, err := a.bundleRevocation(ctx, project, pre)
	if err != nil {
		markUnchecked(pre, err)
		return nil, pre, domain.E(domain.CodeInternal, "bundle revocation could not be checked: %v", err)
	}
	if reason != "" {
		markRevoked(pre, reason)
		de := domain.E(domain.CodeConflict, "bundle %s is revoked: %s", pre.Manifest.BundleID, reason)
		de.Fields = map[string]string{"revoked": reason}
		return nil, pre, de
	}
	if !pre.Valid {
		return nil, pre, domain.E(domain.CodeInvalidInput, "bundle failed verification: %v", pre.Problems)
	}
	if !pre.Trusted {
		return nil, pre, domain.E(domain.CodePolicyDenied, "bundle signing key %s is not trusted", pre.KeyID)
	}
	rel, spec, rep, err := a.Engine.ImportBundleForReplay(ctx, project, data, trusted, p.Subject)
	if err != nil {
		return nil, rep, err
	}
	if !rep.Trusted {
		return nil, rep, domain.E(domain.CodePolicyDenied, "bundle signing key %s is not trusted", rep.KeyID)
	}
	a.audit(ctx, project, "release.create", rel.ID+" (replay of bundle "+rep.Manifest.BundleID+")")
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
		"runtimes":        slices.Clone(campaign.LabRuntimes),
		"plannedRuntimes": map[string]string{"kind-pg": "manifest generation and lab-context guard only"},
		"ai":              map[string]string{"provider": "off", "note": "AI assistance is optional and never decides verdicts"},
		"deploy":          false,
		"exitCodes":       map[string]int{"ok": 0, "policy": 2, "unsafe": 3, "inconclusive": 4, "infra": 5},
		"maxUpload":       bundle.MaxBundleBytes,
		"verdicts":        []string{"TESTED_PASS", "MODEL_ONLY", "MODEL_UNSAFE", "OBSERVED_UNSAFE", "NO_TESTED_PLAN", "INCONCLUSIVE", "UNSUPPORTED", "INFRA_ERROR"},
	}
}
