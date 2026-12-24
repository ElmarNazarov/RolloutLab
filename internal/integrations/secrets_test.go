package integrations

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// RL-FR-28 (§17.3 rotate secrets): a webhook secret is read from NAME_FILE (a mounted secret) or
// NAME; during rotation the previous secret (NAME_PREVIOUS[_FILE]) is accepted until
// NAME_PREVIOUS_UNTIL, so two secrets are valid only inside a bounded grace window. A previous
// secret without an end time is a configuration error, never an open-ended second secret.
func TestWebhookSecretsGraceWindow(t *testing.T) {
	const name = "ROLLOUTLAB_WEBHOOK_SECRET_ROT"
	dir := t.TempDir()
	cur := filepath.Join(dir, "current")
	if err := os.WriteFile(cur, []byte("new-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	t.Setenv(name, "ignored-when-file-is-set")
	t.Setenv(name+"_FILE", cur)
	t.Setenv(name+"_PREVIOUS", "old-secret")
	t.Setenv(name+"_PREVIOUS_UNTIL", now.Add(time.Hour).Format(time.RFC3339))
	c, accepted, err := WebhookSecrets(name, now)
	if err != nil || c != "new-secret" || !slices.Equal(accepted, []string{"new-secret", "old-secret"}) {
		t.Fatalf("inside the grace window: %q %v %v", c, accepted, err)
	}
	if _, accepted, _ := WebhookSecrets(name, now.Add(2*time.Hour)); !slices.Equal(accepted, []string{"new-secret"}) {
		t.Fatalf("after the grace window only the current secret is valid: %v", accepted)
	}
	t.Setenv(name+"_PREVIOUS_UNTIL", "")
	if _, _, err := WebhookSecrets(name, now); err == nil || !strings.Contains(err.Error(), name+"_PREVIOUS_UNTIL") {
		t.Fatalf("a previous secret without an end must be refused: %v", err)
	}
	t.Setenv(name+"_PREVIOUS_UNTIL", now.Add(31*24*time.Hour).Format(time.RFC3339))
	if _, _, err := WebhookSecrets(name, now); err == nil {
		t.Fatal("a grace window longer than 30 days must be refused")
	}
	t.Setenv(name+"_PREVIOUS", "")
	t.Setenv(name+"_PREVIOUS_UNTIL", "")
	t.Setenv(name+"_FILE", filepath.Join(dir, "missing"))
	if _, _, err := WebhookSecrets(name, now); err == nil || strings.Contains(err.Error(), "new-secret") {
		t.Fatalf("an unreadable secret file must fail without echoing secrets: %v", err)
	}
	t.Setenv(name+"_FILE", "")
	if c, accepted, err := WebhookSecrets(name, now); err != nil || c != "ignored-when-file-is-set" || len(accepted) != 1 {
		t.Fatalf("plain env secret: %q %v %v", c, accepted, err)
	}
}

// RL-FR-28: during the grace window the receiver accepts deliveries signed with either secret;
// afterwards the old secret is refused (401).
func TestWebhookAcceptsPreviousSecretDuringRotation(t *testing.T) {
	st, _ := storage.NewMemStore("")
	a := &app.App{Auth: &auth.Service{Store: st}, Store: st, Engine: &campaign.Engine{Store: st}}
	ctx := context.Background()
	owner := &auth.Principal{Kind: "user", Subject: "owner"}
	pr, _ := storage.NewRecord(storage.KindProject, "p1", "p1", map[string]string{"id": "p1"})
	_ = st.Put(ctx, pr)
	_ = a.Auth.SetMember(ctx, auth.Membership{Project: "p1", Subject: "owner", Role: auth.RoleOwner})
	in, err := Register(auth.WithPrincipal(ctx, owner), a, Integration{Project: "p1", Provider: "github", SecretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_G", Spec: "release.yaml", Repo: "acme/shop"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROLLOUTLAB_WEBHOOK_SECRET_G", "new")
	t.Setenv("ROLLOUTLAB_WEBHOOK_SECRET_G_PREVIOUS", "old")
	t.Setenv("ROLLOUTLAB_WEBHOOK_SECRET_G_PREVIOUS_UNTIL", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	srv := httptest.NewServer((&Receiver{App: a, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	post := func(secret, delivery string) int {
		body := `{}`
		req, _ := http.NewRequest("POST", srv.URL+"/p1/"+in.ID, strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", sign(secret, body))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", "issue_comment")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := post("new", "d1"); c != 202 {
		t.Fatalf("current secret: %d", c)
	}
	if c := post("old", "d2"); c != 202 {
		t.Fatalf("previous secret inside the grace window: %d", c)
	}
	if c := post("other", "d3"); c != 401 {
		t.Fatalf("unknown secret: %d", c)
	}
	t.Setenv("ROLLOUTLAB_WEBHOOK_SECRET_G_PREVIOUS_UNTIL", time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	if c := post("old", "d4"); c != 401 {
		t.Fatalf("previous secret after the grace window: %d", c)
	}
	t.Setenv("ROLLOUTLAB_WEBHOOK_SECRET_G_PREVIOUS_UNTIL", "")
	if c := post("new", "d5"); c != 500 {
		t.Fatalf("a misconfigured rotation must fail loudly (500), got %d", c)
	}
}
