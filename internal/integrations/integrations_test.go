package integrations

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

// RL-FR-28, RL-T-25: HMAC verification, delivery dedup, repo binding; no approval capability.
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
	// A rejected delivery leaves no receipt: a redelivery is evaluated again (same verdict).
	if c := post(body, sign("s3cret", body), "d2", "pull_request"); c != 403 {
		t.Fatalf("redelivery of a rejected event: %d", c)
	}
	if c := post(`{}`, sign("s3cret", `{}`), "d3", "issue_comment"); c != 202 {
		t.Fatalf("other events ignored: %d", c)
	}
	if !VerifyGitLab("x", "x") || VerifyGitLab("", "") || VerifyGitLab("x", "y") {
		t.Fatal("gitlab token check")
	}
}

// RL-FR-28, RL-T-25: a delivery whose processing failed (registry briefly unreadable) is not
// recorded as done, so the provider's redelivery with the same id starts the campaign; a
// redelivery after success is acknowledged as a duplicate without a second campaign.
func TestWebhookRedeliveryAfterFailure(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewMemStore("")
	cas, err := storage.NewFSCAS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app.App{Auth: &auth.Service{Store: st}, Store: st, Engine: &campaign.Engine{Store: st, CAS: cas, WorkDir: t.TempDir()}}
	owner := &auth.Principal{Kind: "user", Subject: "owner"}
	setRegistry := func(path string) {
		cur, err := st.Get(ctx, storage.KindProject, "demo-order", "demo-order")
		doc, _ := json.Marshal(app.Project{ID: "demo-order", Name: "Demo", RegistryPath: path, CreatedBy: "owner"})
		if err != nil {
			r, _ := storage.NewRecord(storage.KindProject, "demo-order", "demo-order", app.Project{})
			r.Doc = doc
			if err := st.Put(ctx, r); err != nil {
				t.Fatal(err)
			}
			return
		}
		cur.Doc = doc
		if _, err := st.Update(ctx, cur, cur.Version); err != nil {
			t.Fatal(err)
		}
	}
	setRegistry(filepath.Join(t.TempDir(), "not-there-yet"))
	_ = a.Auth.SetMember(ctx, auth.Membership{Project: "demo-order", Subject: "owner", Role: auth.RoleOwner})
	in, err := Register(auth.WithPrincipal(ctx, owner), a, Integration{Project: "demo-order", Provider: "github", SecretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_R", Spec: "release.yaml", Repo: "acme/shop", Mode: "model"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROLLOUTLAB_WEBHOOK_SECRET_R", "s3cret")
	srv := httptest.NewServer((&Receiver{App: a, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	body := `{"action":"opened","number":7,"pull_request":{"head":{"sha":"` + strings.Repeat("b", 40) + `"}},"repository":{"full_name":"acme/shop"}}`
	post := func() (int, map[string]any) {
		req, _ := http.NewRequest("POST", srv.URL+"/demo-order/"+in.ID, strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", sign("s3cret", body))
		req.Header.Set("X-GitHub-Delivery", "dlv-1")
		req.Header.Set("X-GitHub-Event", "pull_request")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	if c, m := post(); c != 422 {
		t.Fatalf("first delivery with an unreadable registry: %d %v", c, m)
	}
	setRegistry("../../examples/warehouse") // registry readable again
	c, m := post()
	if c != 202 || m["campaign"] == nil {
		t.Fatalf("redelivery after a failed attempt was dropped: %d %v", c, m)
	}
	if c, m := post(); c != 200 || m["status"] != "duplicate" {
		t.Fatalf("redelivery after success: %d %v", c, m)
	}
	recs, _, _ := st.List(ctx, storage.KindCampaign, "demo-order", storage.ListQuery{})
	if len(recs) != 1 {
		t.Fatalf("want exactly one campaign, got %d", len(recs))
	}
}

// RL-FR-28: a delivery for a PR head that was already started under a different integration mode is
// not acknowledged as a duplicate of the old-mode campaign; the idempotency key binds the mode.
func TestWebhookModeChangeIsNotADuplicate(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewMemStore("")
	cas, err := storage.NewFSCAS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app.App{Auth: &auth.Service{Store: st}, Store: st, Engine: &campaign.Engine{Store: st, CAS: cas, WorkDir: t.TempDir()}}
	owner := &auth.Principal{Kind: "user", Subject: "owner"}
	r, _ := storage.NewRecord(storage.KindProject, "demo-order", "demo-order", app.Project{ID: "demo-order", Name: "Demo", RegistryPath: "../../examples/warehouse", CreatedBy: "owner"})
	if err := st.Put(ctx, r); err != nil {
		t.Fatal(err)
	}
	_ = a.Auth.SetMember(ctx, auth.Membership{Project: "demo-order", Subject: "owner", Role: auth.RoleOwner})
	in, err := Register(auth.WithPrincipal(ctx, owner), a, Integration{Project: "demo-order", Provider: "github", SecretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_M", Spec: "release.yaml", Repo: "acme/shop", Mode: "model"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROLLOUTLAB_WEBHOOK_SECRET_M", "s3cret")
	srv := httptest.NewServer((&Receiver{App: a, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler())
	defer srv.Close()
	body := `{"action":"opened","number":9,"pull_request":{"head":{"sha":"` + strings.Repeat("c", 40) + `"}},"repository":{"full_name":"acme/shop"}}`
	post := func(delivery string) (int, map[string]any) {
		req, _ := http.NewRequest("POST", srv.URL+"/demo-order/"+in.ID, strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", sign("s3cret", body))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", "pull_request")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	c, m := post("dlv-a")
	if c != 202 || m["campaign"] == nil {
		t.Fatalf("first delivery: %d %v", c, m)
	}
	first := m["campaign"]
	// The owner switches the integration to full mode; the provider sends the same PR head again.
	rec, err := st.Get(ctx, storage.KindIntegration, "demo-order", in.ID)
	if err != nil {
		t.Fatal(err)
	}
	var cur Integration
	if err := rec.Decode(&cur); err != nil {
		t.Fatal(err)
	}
	cur.Mode = "full"
	rec.Doc, _ = json.Marshal(cur)
	if _, err := st.Update(ctx, rec, rec.Version); err != nil {
		t.Fatal(err)
	}
	c, m = post("dlv-b")
	if m["status"] == "duplicate" || m["campaign"] == first {
		t.Fatalf("mode change acknowledged as a duplicate of the model-mode campaign: %d %v", c, m)
	}
}

// RL-NFR-09, RL-FR-28: the outbox notifier signs the notification with the integration secret,
// sends the stable delivery id, notifies only integrations that started the campaign, refuses
// non-https URLs at registration and reports a failing receiver so the dispatcher retries.
func TestNotifierSignsAndTargetsStartingIntegration(t *testing.T) {
	st, _ := storage.NewMemStore("")
	a := &app.App{Auth: &auth.Service{Store: st}, Store: st, Engine: &campaign.Engine{Store: st}}
	ctx := context.Background()
	owner := auth.WithPrincipal(ctx, &auth.Principal{Kind: "user", Subject: "owner"})
	pr, _ := storage.NewRecord(storage.KindProject, "p1", "p1", map[string]string{"id": "p1"})
	_ = st.Put(ctx, pr)
	_ = a.Auth.SetMember(ctx, auth.Membership{Project: "p1", Subject: "owner", Role: auth.RoleOwner})
	if _, err := Register(owner, a, Integration{Project: "p1", Provider: "github", SecretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_N", Spec: "release.yaml", Repo: "acme/shop", NotifyURL: "http://ci.example/hook"}); err == nil {
		t.Fatal("plain http notifyUrl accepted")
	}
	if _, err := Register(owner, a, Integration{Project: "p1", Provider: "github", SecretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_N", Spec: "release.yaml", Repo: "acme/shop", NotifyURL: "https://user:pw@ci.example/hook"}); err == nil {
		t.Fatal("notifyUrl with credentials accepted")
	}
	var got []*http.Request
	var bodies []string
	status := 500
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, bodies = append(got, r), append(bodies, string(b))
		w.WriteHeader(status)
	}))
	defer srv.Close()
	in, err := Register(owner, a, Integration{Project: "p1", Provider: "github", SecretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_N", Spec: "release.yaml", Repo: "acme/shop", NotifyURL: srv.URL + "/hook"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := Register(owner, a, Integration{Project: "p1", Provider: "github", SecretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_N", Spec: "release.yaml", Repo: "acme/other", NotifyURL: srv.URL + "/other"})
	if err != nil {
		t.Fatal(err)
	}
	_ = other
	t.Setenv("ROLLOUTLAB_WEBHOOK_SECRET_N", "n0tify")
	rc, _ := storage.NewRecord(storage.KindWebhookReceipt, "p1", "whr_1", map[string]any{"integration": in.ID, "delivery": "d1", "campaign": "cmp_1"})
	if err := st.Put(ctx, rc); err != nil {
		t.Fatal(err)
	}
	n := &Notifier{Store: st, Client: srv.Client()}
	msg := campaign.OutboxMessage{Campaign: "cmp_1", Project: "p1", State: "COMPLETED", Verdict: "TESTED_PASS", Attempt: 1}
	if err := n.Deliver(ctx, "obx_1", msg); err == nil {
		t.Fatal("a 500 from the receiver must be reported for retry")
	}
	status = 204
	if err := n.Deliver(ctx, "obx_1", msg); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("notifications: %d (only the starting integration is notified)", len(got))
	}
	for i, r := range got {
		if r.URL.Path != "/hook" || r.Header.Get("X-RolloutLab-Delivery") != "obx_1" {
			t.Fatalf("request %d: %s %v", i, r.URL.Path, r.Header)
		}
		if r.Header.Get("X-RolloutLab-Signature") != sign("n0tify", bodies[i]) {
			t.Fatalf("request %d: bad signature", i)
		}
	}
	var body struct {
		Delivery string                 `json:"delivery"`
		Campaign campaign.OutboxMessage `json:"campaign"`
	}
	if err := json.Unmarshal([]byte(bodies[1]), &body); err != nil || body.Delivery != "obx_1" || body.Campaign.Verdict != "TESTED_PASS" {
		t.Fatalf("body: %s %v", bodies[1], err)
	}
	// A campaign no integration started notifies nobody and succeeds.
	if err := n.Deliver(ctx, "obx_2", campaign.OutboxMessage{Campaign: "cmp_manual", Project: "p1"}); err != nil || len(got) != 2 {
		t.Fatalf("manual campaign: %v (%d requests)", err, len(got))
	}
}
