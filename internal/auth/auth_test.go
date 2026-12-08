package auth

import (
	"context"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

func setup(t *testing.T) (*Service, context.Context) {
	s, _ := storage.NewMemStore("")
	return &Service{Store: s}, context.Background()
}

// RL-T-01 (auth layer): cross-project and role IDOR are denied; revocation applies at once.
func TestRBACAndIsolation(t *testing.T) {
	svc, ctx := setup(t)
	tokA, alice, err := svc.CreatePrincipal(ctx, Principal{Kind: "user", Name: "alice"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, bob, _ := svc.CreatePrincipal(ctx, Principal{Kind: "user", Name: "bob"}, 0)
	for _, p := range []string{"pa", "pb"} {
		r, _ := storage.NewRecord(storage.KindProject, p, p, map[string]string{"id": p})
		_ = svc.Store.Put(ctx, r)
	}
	_ = svc.SetMember(ctx, Membership{Project: "pa", Subject: alice.Subject, Role: RoleDeveloper})
	_ = svc.SetMember(ctx, Membership{Project: "pb", Subject: bob.Subject, Role: RoleOperator})

	got, err := svc.Authenticate(ctx, tokA)
	if err != nil || got.ID != alice.ID {
		t.Fatalf("auth: %v", err)
	}
	if err := svc.Authorize(ctx, alice, "pa", ActCampaignStart); err != nil {
		t.Fatalf("developer should start: %v", err)
	}
	if err := svc.Authorize(ctx, alice, "pb", ActCampaignRead); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("cross-project must be NOT_FOUND, got %v", err)
	}
	if err := svc.Authorize(ctx, alice, "pa", ActApprove); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("developer must not approve, got %v", err)
	}
	if err := svc.Authorize(ctx, bob, "pb", ActEvidenceRead); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("operator must not read evidence, got %v", err)
	}
	if err := svc.Revoke(ctx, alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, tokA); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("revoked token must fail, got %v", err)
	}
	if _, err := svc.Authenticate(ctx, "rlt_forged"); err == nil {
		t.Fatal("forged token accepted")
	}
}

func TestServicePrincipalScopes(t *testing.T) {
	svc, ctx := setup(t)
	if _, _, err := svc.CreatePrincipal(ctx, Principal{Kind: "service", Name: "ci"}, 0); err == nil {
		t.Fatal("unbound service principal accepted")
	}
	if _, _, err := svc.CreatePrincipal(ctx, Principal{Kind: "service", Name: "ci", Project: "pa", Scopes: []string{"admin"}}, 0); err == nil {
		t.Fatal("unknown scope accepted")
	}
	_, ci, err := svc.CreatePrincipal(ctx, Principal{Kind: "service", Name: "ci", Project: "pa", Scopes: []string{"read"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Authorize(ctx, ci, "pa", ActCampaignRead); err != nil {
		t.Fatal(err)
	}
	if err := svc.Authorize(ctx, ci, "pa", ActCampaignStart); err == nil {
		t.Fatal("read scope must not start")
	}
	if err := svc.Authorize(ctx, ci, "pa", ActApprove); err == nil {
		t.Fatal("service principal must never approve")
	}
	if err := svc.Authorize(ctx, ci, "pb", ActCampaignRead); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatal("service principal crossed projects")
	}
}

func TestExpiredToken(t *testing.T) {
	svc, ctx := setup(t)
	tok, _, _ := svc.CreatePrincipal(ctx, Principal{Kind: "user", Name: "x"}, 1)
	if _, err := svc.Authenticate(ctx, tok); err == nil {
		t.Fatal("expired token accepted")
	}
}

// RL-FR-01, RL-T-01: a principal resolved before revocation or expiry (an open SSE stream, a
// long-lived MCP session) is re-checked against the store on every authorization.
func TestAuthorizeRechecksStalePrincipal(t *testing.T) {
	svc, ctx := setup(t)
	tok, ci, err := svc.CreatePrincipal(ctx, Principal{Kind: "service", Name: "ci", Project: "pa", Scopes: []string{"read"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	held, err := svc.Authenticate(ctx, tok) // captured once, like a streaming request context
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Authorize(ctx, held, "pa", ActBundleDownload); err != nil {
		t.Fatal(err)
	}
	if err := svc.Revoke(ctx, ci.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Authorize(ctx, held, "pa", ActBundleDownload); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("revoked principal still authorized: %v", err)
	}

	_, u, err := svc.CreatePrincipal(ctx, Principal{Kind: "user", Name: "short"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_ = svc.SetMember(ctx, Membership{Project: "pa", Subject: u.Subject, Role: RoleDeveloper})
	past := domain.Now().Add(-time.Minute)
	u.ExpiresAt = &past // the token expired while the request was still running
	if err := svc.Authorize(ctx, u, "pa", ActCampaignRead); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("expired principal still authorized: %v", err)
	}

	_, gone, _ := svc.CreatePrincipal(ctx, Principal{Kind: "service", Name: "gone", Project: "pa", Scopes: []string{"read"}}, 0)
	_ = svc.Store.Delete(ctx, storage.KindPrincipal, storage.GlobalProject, gone.ID)
	if err := svc.Authorize(ctx, gone, "pa", ActCampaignRead); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("deleted principal still authorized: %v", err)
	}
}
