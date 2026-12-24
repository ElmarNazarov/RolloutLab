package app

import (
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RL-FR-01 (§17.3 rotate secrets): rotating a service token issues a new token with the same name
// and scopes; the old token stops at once (no grace) or after a bounded grace window, never later
// than its own expiry. Only a project admin rotates, and only tokens of that project.
func TestServiceTokenRotation(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	owner := as(f.ctx, "owner")
	_ = f.a.SetMember(owner, project, "dev", auth.RoleDeveloper)
	oldTok, old, err := f.a.CreateServiceToken(owner, project, "ci", []string{"read", "start"}, 10*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.a.RotateServiceToken(as(f.ctx, "dev"), project, old.ID, 0); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("developer rotated a token: %v", err)
	}
	_, other, _ := f.a.Auth.CreatePrincipal(f.ctx, auth.Principal{Kind: "service", Name: "x", Project: "other", Scopes: []string{"read"}}, time.Hour)
	if _, _, err := f.a.RotateServiceToken(owner, project, other.ID, 0); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("rotated another project's token: %v", err)
	}
	if _, _, err := f.a.RotateServiceToken(owner, project, old.ID, 8*24*time.Hour); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("grace beyond the maximum must be refused: %v", err)
	}

	// With a grace window both tokens work until it ends.
	newTok, np, err := f.a.RotateServiceToken(owner, project, old.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if np.ID == old.ID || np.Name != "ci" || len(np.Scopes) != 2 || np.ExpiresAt == nil || np.ExpiresAt.Sub(np.CreatedAt) != 10*24*time.Hour {
		t.Fatalf("new principal keeps name, scopes and lifetime: %+v", np)
	}
	if newTok == oldTok {
		t.Fatal("rotation must issue a new token value")
	}
	for _, tok := range []string{oldTok, newTok} {
		if _, err := f.a.Auth.Authenticate(f.ctx, tok); err != nil {
			t.Fatalf("inside the grace window both tokens authenticate: %v", err)
		}
	}
	got, _ := f.a.Auth.GetPrincipal(f.ctx, old.ID)
	if got.ExpiresAt == nil || got.ExpiresAt.After(domain.Now().Add(time.Hour+time.Minute)) {
		t.Fatalf("old token must expire at the end of the grace window: %v", got.ExpiresAt)
	}
	restore := domain.Now
	domain.Now = func() time.Time { return restore().Add(2 * time.Hour) }
	if _, err := f.a.Auth.Authenticate(f.ctx, oldTok); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("old token after the grace window: %v", err)
	}
	if _, err := f.a.Auth.Authenticate(f.ctx, newTok); err != nil {
		t.Fatalf("new token after the grace window: %v", err)
	}
	domain.Now = restore

	// Without grace the old token stops at once; a revoked token cannot be rotated.
	tok3, p3, err := f.a.RotateServiceToken(owner, project, np.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Auth.Authenticate(f.ctx, newTok); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("rotation without grace must revoke the old token: %v", err)
	}
	if _, err := f.a.Auth.Authenticate(f.ctx, tok3); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.a.RotateServiceToken(owner, project, np.ID, 0); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("rotating a revoked token: %v", err)
	}
	_ = p3
}
