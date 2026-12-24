// Package auth implements principals, opaque API tokens, OIDC subject mapping and server-side
// project RBAC (RL-FR-01, RL-FR-35). Every request is authorized per entity; non-members get
// NOT_FOUND (no existence leak), members lacking a permission get POLICY_DENIED.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

type Role string

const (
	RoleOwner     Role = "owner"
	RoleAdmin     Role = "admin"
	RoleReviewer  Role = "reviewer"
	RoleDeveloper Role = "developer"
	RoleOperator  Role = "operator"
)

// ValidRole reports whether r is assignable to a human member.
func ValidRole(r Role) bool {
	switch r {
	case RoleOwner, RoleAdmin, RoleReviewer, RoleDeveloper, RoleOperator:
		return true
	}
	return false
}

type Action string

const (
	ActProjectRead    Action = "project.read"
	ActProjectAdmin   Action = "project.admin"
	ActMemberManage   Action = "member.manage"
	ActPolicyWrite    Action = "policy.write"
	ActSourceWrite    Action = "source.write"
	ActReleaseCreate  Action = "release.create"
	ActReleaseRead    Action = "release.read"
	ActCampaignStart  Action = "campaign.start"
	ActCampaignCancel Action = "campaign.cancel"
	ActCampaignRead   Action = "campaign.read"
	ActApprove        Action = "approval.grant"
	ActEvidenceRead   Action = "evidence.read"
	ActBundleExport   Action = "bundle.export"
	ActBundleDownload Action = "bundle.download"
	ActReplay         Action = "replay.start"
	ActOpsRead        Action = "ops.read"
	ActWebhook        Action = "webhook.receive"
	ActContractWrite  Action = "contract.write"
	ActAudit          Action = "audit.read"
)

var readActs = []Action{ActProjectRead, ActReleaseRead, ActCampaignRead}

// permissions is the role matrix (§3, §17.3). Operator never reads raw evidence automatically.
var permissions = map[Role][]Action{
	RoleOwner: {ActProjectRead, ActProjectAdmin, ActMemberManage, ActPolicyWrite, ActSourceWrite, ActReleaseCreate, ActReleaseRead,
		ActCampaignStart, ActCampaignCancel, ActCampaignRead, ActApprove, ActEvidenceRead, ActBundleExport, ActBundleDownload,
		ActReplay, ActOpsRead, ActContractWrite, ActAudit},
	RoleAdmin: {ActProjectRead, ActMemberManage, ActPolicyWrite, ActSourceWrite, ActReleaseCreate, ActReleaseRead,
		ActCampaignStart, ActCampaignCancel, ActCampaignRead, ActApprove, ActEvidenceRead, ActBundleExport, ActBundleDownload,
		ActReplay, ActOpsRead, ActContractWrite, ActAudit},
	RoleReviewer:  append(slices.Clone(readActs), ActApprove, ActEvidenceRead, ActBundleExport, ActBundleDownload, ActAudit),
	RoleDeveloper: append(slices.Clone(readActs), ActSourceWrite, ActReleaseCreate, ActCampaignStart, ActCampaignCancel, ActEvidenceRead, ActBundleExport, ActBundleDownload, ActReplay, ActContractWrite),
	RoleOperator:  {ActProjectRead, ActCampaignRead, ActOpsRead},
}

// scopeActions maps service-principal scopes to actions. Service principals never approve.
var scopeActions = map[string][]Action{
	"read":    append(slices.Clone(readActs), ActEvidenceRead, ActBundleDownload),
	"start":   {ActReleaseCreate, ActCampaignStart, ActCampaignCancel, ActReplay, ActBundleExport},
	"webhook": {ActWebhook},
}

// Allowed reports whether a role grants an action.
func Allowed(r Role, a Action) bool { return slices.Contains(permissions[r], a) }

// Principal is an authenticated identity.
type Principal struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"` // "user" | "service"
	Subject   string     `json:"subject"`
	Name      string     `json:"name"`
	Project   string     `json:"project,omitempty"` // service principals are bound to one project
	Scopes    []string   `json:"scopes,omitempty"`
	Revoked   bool       `json:"revoked"`
	Bootstrap bool       `json:"bootstrap,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

func (p *Principal) IsHuman() bool { return p != nil && p.Kind == "user" }

type ctxKey struct{}

// WithPrincipal stores the principal in a context.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// FromContext returns the principal or nil.
func FromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}

// TokenPrefix marks RolloutLab API tokens (helps secret scanners).
const TokenPrefix = "rlt_"

func hashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return "tok:" + hex.EncodeToString(h[:])
}

// Service manages principals, tokens and membership.
type Service struct {
	Store storage.Store
	OIDC  OIDCVerifier
}

// CreatePrincipal persists a principal and returns a one-time plaintext token.
func (s *Service) CreatePrincipal(ctx context.Context, p Principal, ttl time.Duration) (string, *Principal, error) {
	if p.Kind != "user" && p.Kind != "service" {
		return "", nil, domain.E(domain.CodeInvalidInput, "kind must be user or service")
	}
	if p.Kind == "service" {
		if p.Project == "" {
			return "", nil, domain.E(domain.CodeInvalidInput, "service principal must be bound to a project")
		}
		for _, sc := range p.Scopes {
			if _, ok := scopeActions[sc]; !ok {
				return "", nil, domain.E(domain.CodeInvalidInput, "unknown scope %q", sc)
			}
		}
	}
	if p.Subject == "" {
		p.Subject = p.Kind + ":" + p.Name
	}
	p.ID = domain.NewID("prn")
	p.CreatedAt = domain.Now()
	if ttl > 0 {
		t := p.CreatedAt.Add(ttl)
		p.ExpiresAt = &t
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", nil, err
	}
	tok := TokenPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	rec, err := storage.NewRecord(storage.KindPrincipal, storage.GlobalProject, p.ID, p)
	if err != nil {
		return "", nil, err
	}
	rec.Hash = hashToken(tok)
	rec.Status = "active"
	rec.Parent = p.Project // service principals are listed per project
	if err := s.Store.Put(ctx, rec); err != nil {
		return "", nil, err
	}
	return tok, &p, nil
}

// Authenticate resolves a bearer token or OIDC ID token to a principal.
func (s *Service) Authenticate(ctx context.Context, bearer string) (*Principal, error) {
	bearer = strings.TrimSpace(bearer)
	if bearer == "" {
		return nil, domain.E(domain.CodeUnauthenticated, "missing credentials")
	}
	if strings.HasPrefix(bearer, TokenPrefix) {
		rec, err := s.Store.GetGlobalByHash(ctx, storage.KindPrincipal, hashToken(bearer))
		if storage.IsNotFound(err) {
			return nil, domain.E(domain.CodeUnauthenticated, "invalid token")
		}
		if err != nil {
			// A store failure is not an authentication answer: report it as an error (fail closed).
			return nil, domain.Wrap(domain.CodeInternal, err, "token lookup")
		}
		var p Principal
		if err := rec.Decode(&p); err != nil {
			return nil, err
		}
		if p.Revoked || rec.Status != "active" {
			return nil, domain.E(domain.CodeUnauthenticated, "token revoked")
		}
		if p.ExpiresAt != nil && domain.Now().After(*p.ExpiresAt) {
			return nil, domain.E(domain.CodeUnauthenticated, "token expired")
		}
		return &p, nil
	}
	if s.OIDC != nil {
		sub, name, err := s.OIDC.Verify(ctx, bearer)
		if err != nil {
			return nil, domain.Wrap(domain.CodeUnauthenticated, err, "invalid OIDC token")
		}
		return &Principal{ID: "oidc:" + sub, Kind: "user", Subject: "oidc:" + sub, Name: name}, nil
	}
	return nil, domain.E(domain.CodeUnauthenticated, "invalid token")
}

// storedPrefix marks principals that have a store record (issued API tokens). Others (OIDC
// subjects, the local OS user, webhook integrations) are resolved per request.
const storedPrefix = "prn_"

// current re-checks a principal that was resolved earlier (open SSE stream, MCP session, long
// download): its token must not have expired and, for issued tokens, the stored record must
// still exist and be active. Revocation therefore applies on the next authorization.
func (s *Service) current(ctx context.Context, p *Principal) error {
	now := domain.Now()
	if p.Revoked {
		return domain.E(domain.CodeUnauthenticated, "token revoked")
	}
	if p.ExpiresAt != nil && now.After(*p.ExpiresAt) {
		return domain.E(domain.CodeUnauthenticated, "token expired")
	}
	if !strings.HasPrefix(p.ID, storedPrefix) {
		return nil
	}
	rec, err := s.Store.Get(ctx, storage.KindPrincipal, storage.GlobalProject, p.ID)
	if storage.IsNotFound(err) {
		return domain.E(domain.CodeUnauthenticated, "token revoked")
	}
	if err != nil {
		return err
	}
	var cur Principal
	if err := rec.Decode(&cur); err != nil {
		return err
	}
	if cur.Revoked || rec.Status != "active" {
		return domain.E(domain.CodeUnauthenticated, "token revoked")
	}
	if cur.ExpiresAt != nil && now.After(*cur.ExpiresAt) {
		return domain.E(domain.CodeUnauthenticated, "token expired")
	}
	return nil
}

// GetPrincipal returns a stored principal by id (no token material is stored or returned).
func (s *Service) GetPrincipal(ctx context.Context, id string) (*Principal, error) {
	rec, err := s.Store.Get(ctx, storage.KindPrincipal, storage.GlobalProject, id)
	if err != nil {
		return nil, err
	}
	var p Principal
	if err := rec.Decode(&p); err != nil {
		return nil, err
	}
	p.Revoked = p.Revoked || rec.Status != "active"
	return &p, nil
}

// ServicePrincipals lists the service principals bound to a project, oldest first.
func (s *Service) ServicePrincipals(ctx context.Context, project string) ([]Principal, error) {
	out := []Principal{}
	cursor := ""
	for {
		recs, next, err := s.Store.List(ctx, storage.KindPrincipal, storage.GlobalProject, storage.ListQuery{Cursor: cursor, Limit: 500})
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			var p Principal
			if r.Decode(&p) != nil || p.Kind != "service" || p.Project != project {
				continue
			}
			p.Revoked = p.Revoked || r.Status != "active"
			out = append(out, p)
		}
		if next == "" {
			return out, nil
		}
		cursor = next
	}
}

// Revoke disables a principal immediately (applies to downloads/SSE on the next check).
func (s *Service) Revoke(ctx context.Context, id string) error {
	rec, err := s.Store.Get(ctx, storage.KindPrincipal, storage.GlobalProject, id)
	if err != nil {
		return err
	}
	var p Principal
	if err := rec.Decode(&p); err != nil {
		return err
	}
	p.Revoked = true
	b, _ := json.Marshal(p)
	rec.Doc = b
	rec.Status = "revoked"
	_, err = s.Store.Update(ctx, rec, rec.Version)
	return err
}

// ExpireBy moves a principal's expiry to t when that is earlier than its current expiry (the grace
// window of a rotated token, RL-FR-01). It never extends a token.
func (s *Service) ExpireBy(ctx context.Context, id string, t time.Time) error {
	rec, err := s.Store.Get(ctx, storage.KindPrincipal, storage.GlobalProject, id)
	if err != nil {
		return err
	}
	var p Principal
	if err := rec.Decode(&p); err != nil {
		return err
	}
	if p.ExpiresAt != nil && !t.Before(*p.ExpiresAt) {
		return nil
	}
	t = t.UTC()
	p.ExpiresAt = &t
	b, _ := json.Marshal(p)
	rec.Doc = b
	_, err = s.Store.Update(ctx, rec, rec.Version)
	return err
}

// Membership is a human principal's role in a project.
type Membership struct {
	Project string    `json:"project"`
	Subject string    `json:"subject"`
	Role    Role      `json:"role"`
	AddedBy string    `json:"addedBy"`
	AddedAt time.Time `json:"addedAt"`
}

func memberID(project, subject string) string {
	h := sha256.Sum256([]byte(project + "\x00" + subject))
	return "mem_" + hex.EncodeToString(h[:12])
}

// SetMember adds or changes a member role.
func (s *Service) SetMember(ctx context.Context, m Membership) error {
	if !ValidRole(m.Role) {
		return domain.E(domain.CodeInvalidInput, "invalid role %q", m.Role)
	}
	m.AddedAt = domain.Now()
	rec, err := storage.NewRecord(storage.KindMembership, m.Project, memberID(m.Project, m.Subject), m)
	if err != nil {
		return err
	}
	rec.Key = m.Subject
	rec.Status = string(m.Role)
	if cur, err := s.Store.Get(ctx, storage.KindMembership, m.Project, rec.ID); err == nil {
		rec.Version = cur.Version
		_, err = s.Store.Update(ctx, rec, cur.Version)
		return err
	}
	return s.Store.Put(ctx, rec)
}

// RemoveMember revokes project access.
func (s *Service) RemoveMember(ctx context.Context, project, subject string) error {
	return s.Store.Delete(ctx, storage.KindMembership, project, memberID(project, subject))
}

// RoleOf returns the member role, NOT_FOUND for a non-member, or the store error (callers must not
// read a transient store failure as "not a member" where that would fail open).
func (s *Service) RoleOf(ctx context.Context, project, subject string) (Role, error) {
	rec, err := s.Store.Get(ctx, storage.KindMembership, project, memberID(project, subject))
	if storage.IsNotFound(err) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return Role(rec.Status), nil
}

// Authorize enforces project RBAC for every entity access.
func (s *Service) Authorize(ctx context.Context, p *Principal, project string, a Action) error {
	if p == nil {
		return domain.E(domain.CodeUnauthenticated, "unauthenticated")
	}
	if err := s.current(ctx, p); err != nil {
		return err
	}
	if p.Kind == "service" {
		if p.Project != project {
			return domain.ErrNotFound
		}
		for _, sc := range p.Scopes {
			if slices.Contains(scopeActions[sc], a) {
				return nil
			}
		}
		return domain.E(domain.CodePolicyDenied, "service principal lacks scope for %s", a)
	}
	role, err := s.RoleOf(ctx, project, p.Subject)
	if err != nil {
		return domain.ErrNotFound
	}
	if !Allowed(role, a) {
		return domain.E(domain.CodePolicyDenied, "role %s may not %s", role, a)
	}
	return nil
}

// ProjectsOf lists project IDs a principal can see.
func (s *Service) ProjectsOf(ctx context.Context, p *Principal) ([]string, error) {
	if p.Kind == "service" {
		return []string{p.Project}, nil
	}
	all, err := s.Store.ListAllProjects(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range all {
		if _, err := s.RoleOf(ctx, r.ID, p.Subject); err == nil {
			out = append(out, r.ID)
		}
	}
	return out, nil
}

// OIDCVerifier verifies an ID token and returns subject and display name.
type OIDCVerifier interface {
	Verify(ctx context.Context, rawIDToken string) (subject, name string, err error)
}

// Current re-checks a principal resolved earlier (see current): a revoked or expired token is
// rejected with CodeUnauthenticated.
func (s *Service) Current(ctx context.Context, p *Principal) error { return s.current(ctx, p) }

// UserPrincipals lists the stored user (global) principals, oldest first. A non-empty subject
// limits the list to that subject's tokens (RL-FR-01).
func (s *Service) UserPrincipals(ctx context.Context, subject string) ([]Principal, error) {
	out := []Principal{}
	cursor := ""
	for {
		recs, next, err := s.Store.List(ctx, storage.KindPrincipal, storage.GlobalProject, storage.ListQuery{Cursor: cursor, Limit: 500})
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			var p Principal
			if r.Decode(&p) != nil || p.Kind != "user" || (subject != "" && p.Subject != subject) {
				continue
			}
			p.Revoked = p.Revoked || r.Status != "active"
			out = append(out, p)
		}
		if next == "" {
			return out, nil
		}
		cursor = next
	}
}
