package integrations

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

func sign(secret, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// RL-FR-31, RL-T-29: HMAC verification, delivery dedup, repo binding; no approval capability.
func TestWebhook(t *testing.T) {
	st, _ := storage.NewMemStore("")
	a := &app.App{Auth: &auth.Service{Store: st}, Store: st, Engine: &campaign.Engine{Store: st}}
	ctx := context.Background()
	owner := &auth.Principal{Kind: "user", Subject: "owner"}
	pr, _ := storage.NewRecord(storage.KindProject, "p1", "p1", map[string]string{"id": "p1"})
	_ = st.Put(ctx, pr)
	_ = a.Auth.SetMember(ctx, auth.Membership{Project: "p1", Subject: "owner", Role: auth.RoleOwner})
	in, err := Register(auth.WithPrincipal(ctx, owner), a, Integration{Project: "p1", Provider: "github", SecretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_T", Spec: "release.yaml", Repo: "acme/shop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Register(auth.WithPrincipal(ctx, owner), a, Integration{Project: "p1", Provider: "github", SecretEnv: "HOME", Spec: "x", Repo: "r"}); err == nil {
		t.Fatal("arbitrary env var accepted as secret reference")
	}
	t.Setenv("ROLLOUTLAB_WEBHOOK_SECRET_T", "s3cret")
	rv := &Receiver{App: a, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(rv.Handler())
	defer srv.Close()
	post := func(body, sig, delivery, event string) int {
		req, _ := http.NewRequest("POST", srv.URL+"/p1/"+in.ID, strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", sig)
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", event)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	body := `{"action":"opened","number":7,"pull_request":{"head":{"sha":"` + strings.Repeat("a", 40) + `"}},"repository":{"full_name":"evil/fork"}}`
	if c := post(body, sign("wrong", body), "d1", "pull_request"); c != 401 {
		t.Fatalf("bad signature: %d", c)
	}
	if c := post(body, sign("s3cret", body), "d2", "pull_request"); c != 403 {
		t.Fatalf("unbound repo: %d", c)
	}
	if c := post(body, sign("s3cret", body), "d2", "pull_request"); c != 200 {
		t.Fatalf("duplicate delivery must be acknowledged without effect: %d", c)
	}
	if c := post(`{}`, sign("s3cret", `{}`), "d3", "issue_comment"); c != 202 {
		t.Fatalf("other events ignored: %d", c)
	}
	if !VerifyGitLab("x", "x") || VerifyGitLab("", "") || VerifyGitLab("x", "y") {
		t.Fatal("gitlab token check")
	}
}
