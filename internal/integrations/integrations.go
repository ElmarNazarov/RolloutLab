// Package integrations receives signed GitHub/GitLab webhooks and renders CI review reports.
//
// A webhook never carries code or commands that RolloutLab runs: it only names a pull request
// and commit. The release is imported from the project's trusted registry; the PR head is
// recorded as metadata. Signatures are verified in constant time, deliveries are deduplicated,
// and nothing is published back unless a CI job with its own authorized token posts the report.
package integrations

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// MaxPayload caps webhook bodies.
const MaxPayload = 1 << 20

// Integration binds a webhook endpoint to a project and a release spec in its registry.
type Integration struct {
	ID        string `json:"id"`
	Project   string `json:"project"`
	Provider  string `json:"provider"`  // github|gitlab
	SecretEnv string `json:"secretEnv"` // name of the env var / secret-manager mount holding the secret
	Spec      string `json:"spec"`      // release spec file in the registry
	Mode      string `json:"mode"`      // full|model
	Repo      string `json:"repo"`      // owner/name or group/project that may trigger
	// NotifyURL, when set, receives a signed notification when a campaign started by this
	// integration ends (outbox delivery, RL-NFR-09). HTTPS only; no credentials in the URL.
	NotifyURL string `json:"notifyUrl,omitempty"`
	CreatedBy string `json:"createdBy"`
}

// validNotifyURL accepts an absolute https URL without userinfo, query secrets or fragments.
func validNotifyURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || len(raw) > 512 {
		return domain.E(domain.CodeInvalidInput, "notifyUrl must be an absolute https URL without credentials or fragment")
	}
	return nil
}

var envName = regexp.MustCompile(`^ROLLOUTLAB_WEBHOOK_SECRET_[A-Z0-9_]{1,64}$`)

// Register stores an integration (project admins only).
func Register(ctx context.Context, a *app.App, in Integration) (*Integration, error) {
	p := auth.FromContext(ctx)
	if err := a.Auth.Authorize(ctx, p, in.Project, auth.ActPolicyWrite); err != nil {
		return nil, err
	}
	if in.Provider != "github" && in.Provider != "gitlab" {
		return nil, domain.E(domain.CodeInvalidInput, "provider must be github or gitlab")
	}
	if !envName.MatchString(in.SecretEnv) {
		return nil, domain.E(domain.CodeInvalidInput, "secretEnv must match %s (the secret itself is never stored)", envName)
	}
	if in.Mode == "" {
		in.Mode = "full"
	}
	if in.Repo == "" || in.Spec == "" {
		return nil, domain.E(domain.CodeInvalidInput, "repo and spec are required")
	}
	if in.NotifyURL != "" {
		if err := validNotifyURL(in.NotifyURL); err != nil {
			return nil, err
		}
	}
	in.ID, in.CreatedBy = domain.NewID("int"), p.Subject
	rec, err := storage.NewRecord(storage.KindIntegration, in.Project, in.ID, in)
	if err != nil {
		return nil, err
	}
	return &in, a.Store.Put(ctx, rec)
}

type Receiver struct {
	App   *app.App
	Store storage.Store
	Log   *slog.Logger
	// Now is injectable for tests.
	Now func() time.Time
}

func (r *Receiver) Handler() http.Handler {
	m := chi.NewRouter()
	m.Post("/{project}/{integration}", r.receive)
	return m
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// VerifyGitHub checks X-Hub-Signature-256 in constant time.
func VerifyGitHub(secret, sig string, body []byte) bool {
	want, ok := strings.CutPrefix(sig, "sha256=")
	if !ok || secret == "" {
		return false
	}
	got, err := hex.DecodeString(want)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), got)
}

// MaxSecretGrace bounds the window in which a previous webhook secret is still accepted.
const MaxSecretGrace = 30 * 24 * time.Hour

// WebhookSecrets resolves the secret an integration names by secretEnv (RL-FR-28, §17.3). It is
// read on every delivery, so a rotated secret-manager mount applies without a restart:
//
//   - current: NAME_FILE (a mounted secret file) or else NAME; it signs outgoing notifications.
//   - previous: NAME_PREVIOUS_FILE or NAME_PREVIOUS, accepted for incoming deliveries until
//     NAME_PREVIOUS_UNTIL (RFC 3339, at most 30 days ahead). A previous secret without an end time
//     is a configuration error: two secrets are valid only inside a bounded grace window.
//
// accepted lists the secrets that verify incoming deliveries now (current first). Errors name
// variables and files, never secret values.
func WebhookSecrets(name string, now time.Time) (current string, accepted []string, err error) {
	current, err = secretValue(name)
	if err != nil {
		return "", nil, err
	}
	if current != "" {
		accepted = append(accepted, current)
	}
	prev, err := secretValue(name + "_PREVIOUS")
	if err != nil || prev == "" {
		return current, accepted, err
	}
	until := strings.TrimSpace(os.Getenv(name + "_PREVIOUS_UNTIL"))
	if until == "" {
		return "", nil, domain.E(domain.CodeInvalidInput, "%s_PREVIOUS is set without %s_PREVIOUS_UNTIL (RFC 3339 end of the rotation grace window)", name, name)
	}
	end, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return "", nil, domain.E(domain.CodeInvalidInput, "%s_PREVIOUS_UNTIL %q is not an RFC 3339 time", name, until)
	}
	if end.Sub(now) > MaxSecretGrace {
		return "", nil, domain.E(domain.CodeInvalidInput, "%s_PREVIOUS_UNTIL is more than %s ahead; the rotation grace window is bounded", name, MaxSecretGrace)
	}
	if now.Before(end) {
		accepted = append(accepted, prev)
	}
	return current, accepted, nil
}

// secretValue reads name_FILE (preferred) or name; a named but unreadable file is an error.
func secretValue(name string) (string, error) {
	if f := strings.TrimSpace(os.Getenv(name + "_FILE")); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", domain.E(domain.CodeInternal, "%s_FILE %s cannot be read", name, f)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return os.Getenv(name), nil
}

// VerifyGitLab checks X-Gitlab-Token in constant time.
func VerifyGitLab(secret, tok string) bool {
	return secret != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(tok)) == 1
}

type prEvent struct {
	Action      string `json:"action"`
	Number      int    `json:"number"`
	PullRequest struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	// GitLab merge request hook
	ObjectKind string `json:"object_kind"`
	Project    struct {
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	ObjectAttributes struct {
		IID        int    `json:"iid"`
		Action     string `json:"action"`
		LastCommit struct {
			ID string `json:"id"`
		} `json:"last_commit"`
	} `json:"object_attributes"`
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

func (r *Receiver) receive(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	project, id := chi.URLParam(req, "project"), chi.URLParam(req, "integration")
	rec, err := r.Store.Get(ctx, storage.KindIntegration, project, id)
	if err != nil {
		reply(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	var in Integration
	if rec.Decode(&in) != nil {
		reply(w, 404, map[string]string{"code": "NOT_FOUND"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, MaxPayload+1))
	if err != nil || len(body) > MaxPayload {
		reply(w, 413, map[string]string{"code": "RESOURCE_LIMIT"})
		return
	}
	_, secrets, serr := WebhookSecrets(in.SecretEnv, domain.Now())
	if serr != nil {
		r.Log.Error("webhook secret configuration", "integration", in.ID, "err", serr)
		reply(w, 500, map[string]string{"code": "INTERNAL_ERROR"})
		return
	}
	verified := func(check func(secret string) bool) bool {
		ok := false
		for _, s := range secrets {
			ok = check(s) || ok // check every accepted secret: no early exit on which one matched
		}
		return ok
	}
	var delivery string
	switch in.Provider {
	case "github":
		if !verified(func(s string) bool { return VerifyGitHub(s, req.Header.Get("X-Hub-Signature-256"), body) }) {
			reply(w, 401, map[string]string{"code": "UNAUTHENTICATED"})
			return
		}
		delivery = req.Header.Get("X-GitHub-Delivery")
		if ev := req.Header.Get("X-GitHub-Event"); ev == "ping" {
			reply(w, 200, map[string]string{"status": "pong"})
			return
		} else if ev != "pull_request" {
			reply(w, 202, map[string]string{"status": "ignored", "reason": "event " + ev})
			return
		}
	case "gitlab":
		if !verified(func(s string) bool { return VerifyGitLab(s, req.Header.Get("X-Gitlab-Token")) }) {
			reply(w, 401, map[string]string{"code": "UNAUTHENTICATED"})
			return
		}
		delivery = req.Header.Get("X-Gitlab-Event-UUID")
	}
	if delivery == "" || len(delivery) > 128 {
		reply(w, 400, map[string]string{"code": "INVALID_INPUT", "detail": "missing delivery id"})
		return
	}
	// Replay protection: a delivery id whose campaign was accepted is acknowledged as a duplicate.
	// The receipt is written only after success, so a provider redelivery of a delivery that failed
	// (transient store or registry error) is processed again (at-least-once senders, RL-FR-28).
	// Concurrent duplicates converge on one campaign through the StartCampaign idempotency key.
	receiptKey := in.ID + ":" + delivery
	if _, err := r.Store.GetByKey(ctx, storage.KindWebhookReceipt, project, receiptKey); err == nil {
		reply(w, 200, map[string]string{"status": "duplicate"})
		return
	} else if !storage.IsNotFound(err) {
		reply(w, 500, map[string]string{"code": "INTERNAL_ERROR"})
		return
	}
	var ev prEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		reply(w, 400, map[string]string{"code": "INVALID_INPUT"})
		return
	}
	repo, num, sha, action := ev.Repository.FullName, ev.Number, ev.PullRequest.Head.SHA, ev.Action
	if in.Provider == "gitlab" {
		repo, num, sha, action = ev.Project.PathWithNamespace, ev.ObjectAttributes.IID, ev.ObjectAttributes.LastCommit.ID, ev.ObjectAttributes.Action
		if ev.ObjectKind != "merge_request" {
			reply(w, 202, map[string]string{"status": "ignored"})
			return
		}
	}
	if repo != in.Repo {
		reply(w, 403, map[string]string{"code": "POLICY_DENIED", "detail": "repository is not bound to this integration"})
		return
	}
	switch action {
	case "opened", "synchronize", "reopened", "open", "update", "reopen":
	default:
		reply(w, 202, map[string]string{"status": "ignored", "reason": "action " + action})
		return
	}
	if !shaRe.MatchString(sha) {
		reply(w, 400, map[string]string{"code": "INVALID_INPUT", "detail": "head sha"})
		return
	}
	// The integration acts as a project-bound service principal with start scope; it can never approve.
	svc := &auth.Principal{ID: "integration:" + in.ID, Kind: "service", Subject: "integration:" + in.ID, Project: project, Scopes: []string{"start", "read"}}
	sctx := auth.WithPrincipal(ctx, svc)
	rel, err := r.App.CreateRelease(sctx, project, in.Spec)
	if err != nil {
		r.Log.Warn("webhook release import failed", "project", project, "integration", id, "err", err)
		reply(w, 422, map[string]string{"code": string(domain.CodeOf(err))})
		return
	}
	// The key binds the integration mode: after a mode change the same PR head starts a new campaign
	// instead of being acknowledged as a duplicate of the old-mode one.
	idem := fmt.Sprintf("%s:%s#%d@%s:%s:%s", in.Provider, repo, num, sha, rel.Resolved.Digest, in.Mode)
	c, _, err := r.App.StartCampaign(sctx, project, rel.ID, campaign.Options{Mode: in.Mode, IdempotencyKey: idem})
	if domain.CodeOf(err) == domain.CodeConflict {
		// A concurrent or earlier delivery of the same PR head already started the campaign
		// (from its own release import): acknowledge it instead of failing.
		if prev, gerr := r.Store.GetByKey(ctx, storage.KindCampaign, project, idem); gerr == nil {
			reply(w, 200, map[string]any{"status": "duplicate", "campaign": prev.ID, "pr": num, "head": sha})
			return
		}
	}
	if err != nil {
		r.Log.Warn("webhook campaign start failed", "project", project, "integration", id, "err", err)
		reply(w, 422, map[string]string{"code": string(domain.CodeOf(err))})
		return
	}
	receipt, _ := storage.NewRecord(storage.KindWebhookReceipt, project, domain.NewID("whr"),
		map[string]any{"integration": id, "delivery": delivery, "campaign": c.ID, "at": domain.Now()})
	receipt.Key = receiptKey
	if err := r.Store.Put(ctx, receipt); err != nil && !storage.IsConflict(err) {
		// The campaign exists; a redelivery finds it again through the idempotency key.
		r.Log.Warn("webhook receipt not recorded", "project", project, "integration", id, "err", err)
	}
	reply(w, 202, map[string]any{"status": "accepted", "campaign": c.ID, "state": c.State, "release": rel.ID, "pr": num, "head": sha})
}

// MarkdownReport renders the CI review comment: exact digests, plan, verdict and gate. It never
// says "safe"; it states what was tested and what was not.
func MarkdownReport(res *campaign.Result) string {
	var b strings.Builder
	icon := map[bool]string{true: "✅", false: "⛔"}[res.Gate.Passed]
	fmt.Fprintf(&b, "### RolloutLab rehearsal %s `%s`\n\n", icon, res.Verdict)
	fmt.Fprintf(&b, "| | |\n|---|---|\n| Campaign | `%s` |\n| Release spec digest | `%s` |\n| Release digest | `%s` |\n| IR digest | `%s` |\n| Plan digest | `%s` |\n| Gate (%s) | `%s` exit %d |\n| Negative control | `%s` |\n\n",
		res.CampaignID, res.Digests["releaseSpec"], res.Digests["release"], res.Digests["ir"], res.Digests["plan"], res.Gate.Mode, res.Gate.Outcome, res.Gate.ExitCode, res.NegativeControl)
	if res.SelectedCandidate != nil {
		for _, c := range res.Candidates {
			if c.ID != *res.SelectedCandidate {
				continue
			}
			fmt.Fprintf(&b, "**Selected plan `%s`** (lab %s):\n\n", c.ID, c.LabVerdict)
			for i, a := range c.Actions {
				fmt.Fprintf(&b, "%d. `%s`\n", i+1, a)
			}
			if len(c.Recovery) > 0 {
				b.WriteString("\nRecovery: ")
				for _, rv := range c.Recovery {
					fmt.Fprintf(&b, "after %d → `%s` ", rv.AfterSteps, rv.Verdict)
				}
				b.WriteString("\n")
			}
		}
	}
	b.WriteString("\n| Candidate | Origin | Model | Lab |\n|---|---|---|---|\n")
	for _, c := range res.Candidates {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", c.ID, c.Origin, c.ModelVerdict, orDash(c.LabVerdict))
	}
	fmt.Fprintf(&b, "\n**Scope:** %s\n", res.Coverage.Statement)
	for _, u := range res.Coverage.Untested {
		fmt.Fprintf(&b, "- untested: %s\n", u)
	}
	b.WriteString("\n_Evidence from an isolated lab with synthetic data. Not a production guarantee; nothing was deployed._\n")
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "–"
	}
	return s
}

// Notifier is the outbox sink that tells integrations how the campaigns they started ended
// (RL-NFR-09, RL-FR-28). It POSTs the notification as JSON to the integration's notifyUrl, signed
// with HMAC-SHA256 over the body using the integration's webhook secret
// (X-RolloutLab-Signature: sha256=<hex>). X-RolloutLab-Delivery carries the outbox id, which stays
// the same on every retry, so receivers drop repeats. Redirects are never followed.
type Notifier struct {
	Store  storage.Store
	Client *http.Client
}

func (n *Notifier) Name() string { return "integrations" }

func (n *Notifier) client() *http.Client {
	if n.Client != nil {
		return n.Client
	}
	return &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// notification is the body sent to a notifyUrl.
type notification struct {
	Delivery    string                 `json:"delivery"`
	Integration string                 `json:"integration"`
	Campaign    campaign.OutboxMessage `json:"campaign"`
	ResultsAPI  string                 `json:"resultsApi"`
}

func (n *Notifier) Deliver(ctx context.Context, deliveryID string, msg campaign.OutboxMessage) error {
	targets, err := n.integrationsOf(ctx, msg.Project, msg.Campaign)
	if err != nil {
		return err
	}
	var errs []string
	for _, in := range targets {
		if in.NotifyURL == "" {
			continue
		}
		if err := validNotifyURL(in.NotifyURL); err != nil {
			errs = append(errs, in.ID+": "+err.Error())
			continue
		}
		secret, _, err := WebhookSecrets(in.SecretEnv, domain.Now())
		if err != nil {
			errs = append(errs, in.ID+": "+err.Error())
			continue
		}
		if secret == "" {
			errs = append(errs, in.ID+": webhook secret "+in.SecretEnv+" (or "+in.SecretEnv+"_FILE) is not set")
			continue
		}
		body, err := json.Marshal(notification{Delivery: deliveryID, Integration: in.ID, Campaign: msg,
			ResultsAPI: fmt.Sprintf("/v1/projects/%s/campaigns/%s/results", msg.Project, msg.Campaign)})
		if err != nil {
			return err
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, in.NotifyURL, bytes.NewReader(body))
		if err != nil {
			errs = append(errs, in.ID+": "+err.Error())
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-RolloutLab-Delivery", deliveryID)
		req.Header.Set("X-RolloutLab-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		resp, err := n.client().Do(req)
		if err != nil {
			errs = append(errs, in.ID+": "+err.Error())
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			errs = append(errs, fmt.Sprintf("%s: notifyUrl answered %d", in.ID, resp.StatusCode))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// integrationsOf finds the integrations whose webhook deliveries started the campaign.
func (n *Notifier) integrationsOf(ctx context.Context, project, campaignID string) ([]Integration, error) {
	seen := map[string]bool{}
	var out []Integration
	cursor := ""
	for {
		recs, next, err := n.Store.List(ctx, storage.KindWebhookReceipt, project, storage.ListQuery{Cursor: cursor, Limit: 200})
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			var rc struct {
				Integration string `json:"integration"`
				Campaign    string `json:"campaign"`
			}
			if r.Decode(&rc) != nil || rc.Campaign != campaignID || seen[rc.Integration] {
				continue
			}
			seen[rc.Integration] = true
			ir, err := n.Store.Get(ctx, storage.KindIntegration, project, rc.Integration)
			if storage.IsNotFound(err) {
				continue // integration removed since: nobody to notify
			}
			if err != nil {
				return nil, err
			}
			var in Integration
			if err := ir.Decode(&in); err != nil {
				return nil, err
			}
			out = append(out, in)
		}
		if next == "" {
			return out, nil
		}
		cursor = next
	}
}
