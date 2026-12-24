package auth

import (
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RL-FR-01: ExpireBy shortens a token's lifetime (rotation grace window) and never extends it.
func TestExpireByNeverExtends(t *testing.T) {
	svc, ctx := setup(t)
	tok, p, err := svc.CreatePrincipal(ctx, Principal{Kind: "service", Name: "ci", Project: "pa", Scopes: []string{"read"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ExpireBy(ctx, p.ID, domain.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.GetPrincipal(ctx, p.ID)
	if got.ExpiresAt.After(p.ExpiresAt.Add(time.Second)) {
		t.Fatalf("ExpireBy extended the token: %v -> %v", p.ExpiresAt, got.ExpiresAt)
	}
	if err := svc.ExpireBy(ctx, p.ID, domain.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, tok); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("expired by ExpireBy: %v", err)
	}
}
