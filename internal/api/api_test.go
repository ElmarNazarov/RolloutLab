package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"go.yaml.in/yaml/v3"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

type env struct {
	srv    *httptest.Server
	eng    *campaign.Engine
	app    *app.App
	tokens map[string]string
}

func setup(t *testing.T) *env {
	t.Helper()
	bin, err := compiler.FindPlanner()
	if err != nil {
		t.Skip("planner binary not built")
	}
	st, _ := storage.NewMemStore("")
	cas, _ := storage.NewFSCAS(t.TempDir())
	signer, _ := bundle.LoadOrCreateSigner(filepath.Join(t.TempDir(), "k"))
	eng := &campaign.Engine{Store: st, CAS: cas, Planner: &compiler.Planner{Binary: bin, Timeout: time.Minute}, Signer: signer, Worker: "w", WorkDir: t.TempDir(), Version: "test"}
	as := &auth.Service{Store: st}
	a := &app.App{Auth: as, Engine: eng, Store: st, RegistryRoots: []string{"../../examples"}, Version: "test"}
	s := &Server{App: a, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), SSEPoll: 50 * time.Millisecond}
	e := &env{srv: httptest.NewServer(s.Handler()), eng: eng, app: a, tokens: map[string]string{}}
	t.Cleanup(e.srv.Close)
	for _, u := range []string{"owner", "dev", "reviewer", "stranger"} {
		tok, _, err := as.CreatePrincipal(context.Background(), auth.Principal{Kind: "user", Subject: u + "@example.test", Name: u}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		e.tokens[u] = tok
	}
	return e
}

func (e *env) do(t *testing.T, who, method, path string, body any, hdr ...string) (*http.Response, map[string]any) {
	t.Helper()
	var rd io.Reader
	if b, ok := body.([]byte); ok {
		rd = bytes.NewReader(b)
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if who != "" {
		req.Header.Set("Authorization", "Bearer "+e.tokens[who])
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m == nil {
		m = map[string]any{"_raw": raw}
	}
	return resp, m
}

func expect(t *testing.T, resp *http.Response, m map[string]any, code int) {
	t.Helper()
	if resp.StatusCode != code {
		t.Fatalf("%s %s: status %d, want %d: %v", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, code, m)
	}
}

// RL-FR-01, RL-FR-29, RL-T-01, RL-T-26: problem+json, authz per entity, idempotency, approvals, SSE, bundles.
func TestAPIFlow(t *testing.T) {
	e := setup(t)
	resp, m := e.do(t, "", "GET", "/v1/projects", nil)
	expect(t, resp, m, 401)
	if resp.Header.Get("Content-Type") != "application/problem+json" || m["code"] != "UNAUTHENTICATED" || m["request_id"] == "" {
		t.Fatalf("problem: %v", m)
	}
	resp, m = e.do(t, "owner", "POST", "/v1/projects", map[string]any{"id": "demo-order", "name": "Demo", "registryPath": "../../examples/warehouse"})
	expect(t, resp, m, 201)
	resp, m = e.do(t, "owner", "POST", "/v1/projects", map[string]any{"id": "evil", "registryPath": "/etc"})
	expect(t, resp, m, 403)
	for who, role := range map[string]string{"dev": "developer", "reviewer": "reviewer"} {
		resp, m = e.do(t, "owner", "PUT", "/v1/projects/demo-order/members/"+who+"@example.test", map[string]any{"role": role})
		expect(t, resp, m, 200)
	}
	// Non-members get 404, not 403 (no existence oracle).
	resp, m = e.do(t, "stranger", "GET", "/v1/projects/demo-order", nil)
	expect(t, resp, m, 404)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/releases", map[string]any{"specFile": "release.yaml"})
	expect(t, resp, m, 201)
	rel := m["id"].(string)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/releases/"+rel+"/validate", nil)
	expect(t, resp, m, 200)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/releases/"+rel+"/campaigns", map[string]any{"mode": "model"}, "Idempotency-Key", "pr-42")
	expect(t, resp, m, 201)
	cid := m["id"].(string)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/releases/"+rel+"/campaigns", map[string]any{"mode": "model"}, "Idempotency-Key", "pr-42")
	expect(t, resp, m, 200)
	if m["id"] != cid {
		t.Fatal("idempotent replay returned another campaign")
	}
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/releases/"+rel+"/campaigns", map[string]any{"mode": "full"}, "Idempotency-Key", "pr-42")
	expect(t, resp, m, 409)
	resp, m = e.do(t, "dev", "GET", "/v1/projects/demo-order/campaigns/"+cid, nil)
	expect(t, resp, m, 200)
	pending := m["pendingApproval"].([]any)
	if m["state"] != "WAITING_APPROVAL" || len(pending) == 0 {
		t.Fatalf("%v", m["state"])
	}
	first := pending[0].(map[string]any)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/campaigns/"+cid+"/approvals", map[string]any{"resource": first["resource"], "digest": first["digest"]})
	expect(t, resp, m, 403)
	resp, m = e.do(t, "reviewer", "POST", "/v1/projects/demo-order/campaigns/"+cid+"/approvals", map[string]any{"resource": first["resource"], "digest": "sha256:" + strings.Repeat("1", 64)})
	expect(t, resp, m, 422)
	for _, p := range pending {
		pm := p.(map[string]any)
		resp, m = e.do(t, "reviewer", "POST", "/v1/projects/demo-order/campaigns/"+cid+"/approvals", map[string]any{"resource": pm["resource"], "digest": pm["digest"], "comment": "ok"})
		expect(t, resp, m, 200)
	}
	if m["state"] != "QUEUED" {
		t.Fatalf("after approvals: %v", m["state"])
	}
	if _, err := e.eng.RunToCompletion(context.Background(), "demo-order", cid); err != nil {
		t.Fatal(err)
	}
	resp, m = e.do(t, "dev", "GET", "/v1/projects/demo-order/campaigns/"+cid+"/gate", nil)
	expect(t, resp, m, 200)
	if m["verdict"] != "MODEL_ONLY" || m["gate"].(map[string]any)["exitCode"].(float64) != 4 ||
		m["passed"] != false || m["exitCode"].(float64) != 4 || m["state"] == nil {
		t.Fatalf("gate: %v", m)
	}
	for _, p := range []string{"graph", "candidates", "coverage", "results"} {
		resp, m = e.do(t, "reviewer", "GET", "/v1/projects/demo-order/campaigns/"+cid+"/"+p, nil)
		expect(t, resp, m, 200)
	}
	// SSE: ordered ids, ends at "finished".
	req, _ := http.NewRequest("GET", e.srv.URL+"/v1/projects/demo-order/campaigns/"+cid+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+e.tokens["dev"])
	req.Header.Set("Accept", "text/event-stream")
	sresp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(sresp.Body)
	ids, finished := 0, false
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "id: ") {
			ids++
		}
		if line == "event: finished" {
			finished = true
		}
	}
	sresp.Body.Close()
	if ids < 5 || !finished {
		t.Fatalf("sse ids=%d finished=%v", ids, finished)
	}
	resp, m = e.do(t, "dev", "GET", "/v1/projects/demo-order/campaigns/"+cid, nil)
	bid := m["bundleId"].(string)
	resp, m = e.do(t, "dev", "GET", "/v1/projects/demo-order/bundles/"+bid+"/download", nil)
	expect(t, resp, m, 200)
	zipb := m["_raw"].([]byte)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/bundles:inspect", zipb)
	expect(t, resp, m, 200)
	if m["valid"] != true || m["trusted"] != true {
		t.Fatalf("inspect: %v", m)
	}
	tampered := bytes.Clone(zipb)
	tampered[len(tampered)/3] ^= 0xff
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/bundles:inspect", tampered)
	if m["valid"] == true {
		t.Fatal("tampered bundle reported valid")
	}
	// RL-FR-29: on-demand recovery trials for a candidate of the finished campaign; they never gate
	// as pass.
	resp, m = e.do(t, "reviewer", "GET", "/v1/projects/demo-order/campaigns/"+cid+"/candidates", nil)
	expect(t, resp, m, 200)
	cand := m["items"].([]any)[0].(map[string]any)["id"].(string)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/campaigns/"+cid+"/candidates/"+cand+"/recovery-trials", map[string]any{"checkpoints": []int{0}})
	expect(t, resp, m, 422)
	resp, m = e.do(t, "reviewer", "POST", "/v1/projects/demo-order/campaigns/"+cid+"/candidates/"+cand+"/recovery-trials", map[string]any{})
	expect(t, resp, m, 403)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/campaigns/"+cid+"/candidates/"+cand+"/recovery-trials", map[string]any{"checkpoints": []int{1}}, "Idempotency-Key", "trial-1")
	expect(t, resp, m, 201)
	tid := m["id"].(string)
	if tr := m["trial"].(map[string]any); tr["parent"] != cid || tr["candidate"] != cand || m["mode"] != "full" {
		t.Fatalf("trial campaign: %v", m)
	}
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/campaigns/"+cid+"/candidates/"+cand+"/recovery-trials", map[string]any{"checkpoints": []int{1}}, "Idempotency-Key", "trial-1")
	expect(t, resp, m, 200)
	if m["id"] != tid {
		t.Fatalf("idempotent retry started another trial: %v", m["id"])
	}
	if pend, ok := m["pendingApproval"].([]any); ok {
		for _, p := range pend {
			pm := p.(map[string]any)
			resp, m = e.do(t, "reviewer", "POST", "/v1/projects/demo-order/campaigns/"+tid+"/approvals", map[string]any{"resource": pm["resource"], "digest": pm["digest"]})
			expect(t, resp, m, 200)
		}
	}
	if _, err := e.eng.RunToCompletion(context.Background(), "demo-order", tid); err != nil {
		t.Fatal(err)
	}
	resp, m = e.do(t, "dev", "GET", "/v1/projects/demo-order/campaigns/"+tid+"/gate", nil)
	expect(t, resp, m, 200)
	// The example's images are not pinned in this environment: the lab trial waits for them and
	// its gate blocks (the docker suite runs a trial to completion).
	if m["passed"] != false || m["state"] != "WAITING_INPUT" {
		t.Fatalf("trial gate: %v", m)
	}
	// Service token with read scope cannot start work and can never approve.
	resp, m = e.do(t, "owner", "POST", "/v1/projects/demo-order/tokens", map[string]any{"name": "ci", "scopes": []string{"read"}})
	expect(t, resp, m, 201)
	e.tokens["ci"] = m["token"].(string)
	resp, m = e.do(t, "ci", "GET", "/v1/projects/demo-order/campaigns/"+cid+"/gate", nil)
	expect(t, resp, m, 200)
	resp, m = e.do(t, "ci", "POST", "/v1/projects/demo-order/releases/"+rel+"/campaigns", map[string]any{"mode": "model"})
	expect(t, resp, m, 403)
	resp, m = e.do(t, "ci", "POST", "/v1/projects/demo-order/campaigns/"+cid+"/approvals", map[string]any{"resource": first["resource"], "digest": first["digest"]})
	expect(t, resp, m, 403)
	resp, m = e.do(t, "owner", "GET", "/v1/projects/demo-order/audit", nil)
	expect(t, resp, m, 200)
	// RL-FR-34: artifact deletion needs project administration and a reason; a legal hold blocks it;
	// afterwards the result is gone and the campaign metadata stays.
	art := "/v1/projects/demo-order/campaigns/" + cid + "/artifacts:delete"
	resp, m = e.do(t, "dev", "POST", art, map[string]any{"reason": "cleanup"})
	expect(t, resp, m, 403)
	resp, m = e.do(t, "owner", "POST", art, map[string]any{"reason": " "})
	expect(t, resp, m, 422)
	resp, m = e.do(t, "owner", "PUT", "/v1/projects/demo-order/campaigns/"+cid+"/legal-hold", map[string]any{"hold": true, "reason": "audit"})
	expect(t, resp, m, 200)
	resp, m = e.do(t, "owner", "POST", art, map[string]any{"reason": "cleanup"})
	expect(t, resp, m, 403)
	resp, m = e.do(t, "owner", "PUT", "/v1/projects/demo-order/campaigns/"+cid+"/legal-hold", map[string]any{"hold": false, "reason": "audit closed"})
	expect(t, resp, m, 200)
	resp, m = e.do(t, "owner", "POST", art, map[string]any{"reason": "cleanup"})
	expect(t, resp, m, 200)
	if m["artifactsDeleted"] == nil || m["verdict"] != "MODEL_ONLY" {
		t.Fatalf("after deletion: %v", m)
	}
	resp, m = e.do(t, "dev", "GET", "/v1/projects/demo-order/campaigns/"+cid+"/results", nil)
	expect(t, resp, m, 404)
	resp, m = e.do(t, "", "GET", "/v1/openapi.yaml", nil)
	expect(t, resp, m, 200)
}

// sse opens an event stream and returns a channel of its lines (closed when the stream ends).
func (e *env) sse(t *testing.T, base, who, path string) <-chan string {
	t.Helper()
	req, _ := http.NewRequest("GET", base+path, nil)
	req.Header.Set("Authorization", "Bearer "+e.tokens[who])
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("stream: %d", resp.StatusCode)
	}
	lines := make(chan string, 1024)
	go func() {
		defer close(lines)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	return lines
}

// waitEnd drains a stream until it closes and returns all lines; it fails after d.
func waitEnd(t *testing.T, lines <-chan string, d time.Duration) []string {
	t.Helper()
	var got []string
	timeout := time.After(d)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return got
			}
			got = append(got, l)
		case <-timeout:
			t.Fatalf("stream still open after %s: %v", d, got)
		}
	}
}

// RL-FR-01, RL-T-01, SD-11: service tokens are listed and revoked over REST by member managers;
// revocation ends open SSE streams and denies downloads at once; streams have a bounded lifetime.
func TestTokenRevocationEndsAccess(t *testing.T) {
	e := setup(t)
	resp, m := e.do(t, "owner", "POST", "/v1/projects", map[string]any{"id": "demo-order", "name": "Demo", "registryPath": "../../examples/warehouse"})
	expect(t, resp, m, 201)
	resp, m = e.do(t, "owner", "PUT", "/v1/projects/demo-order/members/dev@example.test", map[string]any{"role": "developer"})
	expect(t, resp, m, 200)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/releases", map[string]any{"specFile": "release.yaml"})
	expect(t, resp, m, 201)
	rel := m["id"].(string)
	resp, m = e.do(t, "dev", "POST", "/v1/projects/demo-order/releases/"+rel+"/campaigns", map[string]any{"mode": "model"})
	expect(t, resp, m, 201)
	cid := m["id"].(string) // waits for approval: its stream stays open
	resp, m = e.do(t, "owner", "POST", "/v1/projects/demo-order/tokens", map[string]any{"name": "ci", "scopes": []string{"read"}})
	expect(t, resp, m, 201)
	e.tokens["ci"] = m["token"].(string)
	prn := m["principal"].(map[string]any)["id"].(string)

	resp, m = e.do(t, "owner", "GET", "/v1/projects/demo-order/tokens", nil)
	expect(t, resp, m, 200)
	if items := m["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != prn {
		t.Fatalf("tokens: %v", m)
	}
	resp, m = e.do(t, "dev", "GET", "/v1/projects/demo-order/tokens", nil)
	expect(t, resp, m, 403)
	resp, m = e.do(t, "dev", "DELETE", "/v1/projects/demo-order/tokens/"+prn, nil)
	expect(t, resp, m, 403)
	resp, m = e.do(t, "stranger", "DELETE", "/v1/projects/demo-order/tokens/"+prn, nil)
	expect(t, resp, m, 404)

	stream := e.sse(t, e.srv.URL, "ci", "/v1/projects/demo-order/campaigns/"+cid+"/events")
	select {
	case l := <-stream:
		if l == "" {
			t.Fatal("empty first line")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no events on stream")
	}
	resp, m = e.do(t, "owner", "DELETE", "/v1/projects/demo-order/tokens/"+prn, nil)
	expect(t, resp, m, 204)
	got := waitEnd(t, stream, 10*time.Second)
	if !slices.Contains(got, "event: error") || !slices.Contains(got, `data: "UNAUTHENTICATED"`) {
		t.Fatalf("revoked stream did not end with an authentication error: %v", got)
	}
	// RL-FR-01: user (global) tokens are revoked through /v1/tokens. A user sees and revokes only
	// its own; the token of another user is NOT_FOUND; a service token is not a user token.
	resp, m = e.do(t, "reviewer", "GET", "/v1/tokens", nil)
	expect(t, resp, m, 200)
	items := m["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["subject"] != "reviewer@example.test" {
		t.Fatalf("user tokens: %v", m)
	}
	reviewerID := items[0].(map[string]any)["id"].(string)
	resp, m = e.do(t, "stranger", "DELETE", "/v1/tokens/"+reviewerID, nil)
	expect(t, resp, m, 404)
	resp, m = e.do(t, "owner", "DELETE", "/v1/tokens/"+prn, nil)
	expect(t, resp, m, 404)
	resp, m = e.do(t, "reviewer", "DELETE", "/v1/tokens/"+reviewerID, nil)
	expect(t, resp, m, 204)
	resp, m = e.do(t, "reviewer", "GET", "/v1/tokens", nil)
	expect(t, resp, m, 401)

	// Per-request authentication also rejects the revoked token on new requests.
	resp, m = e.do(t, "ci", "GET", "/v1/projects/demo-order/bundles/bdl_any/download", nil)
	expect(t, resp, m, 401)
	resp, m = e.do(t, "ci", "GET", "/v1/projects/demo-order/campaigns/"+cid, nil)
	expect(t, resp, m, 401)

	// RL-FR-01: a token that expires while its stream is open loses the stream too (the stream
	// re-authorizes against the stored principal on every poll, not only at connect time).
	resp, m = e.do(t, "owner", "POST", "/v1/projects/demo-order/tokens", map[string]any{"name": "short", "scopes": []string{"read"}, "ttlSeconds": 2})
	expect(t, resp, m, 201)
	e.tokens["short"] = m["token"].(string)
	stream = e.sse(t, e.srv.URL, "short", "/v1/projects/demo-order/campaigns/"+cid+"/events")
	select {
	case l := <-stream:
		if l == "" {
			t.Fatal("empty first line")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no events on stream")
	}
	got = waitEnd(t, stream, 15*time.Second)
	if !slices.Contains(got, "event: error") || !slices.Contains(got, `data: "UNAUTHENTICATED"`) {
		t.Fatalf("expired token's stream did not end with an authentication error: %v", got)
	}

	// Policies and sources (§9) are readable by members, invisible to strangers.
	for _, p := range []string{"policies", "sources"} {
		resp, m = e.do(t, "dev", "GET", "/v1/projects/demo-order/"+p, nil)
		expect(t, resp, m, 200)
		if len(m["items"].([]any)) == 0 {
			t.Fatalf("%s: empty", p)
		}
		resp, m = e.do(t, "stranger", "GET", "/v1/projects/demo-order/"+p, nil)
		expect(t, resp, m, 404)
	}

	// Bounded stream lifetime.
	short := &Server{App: e.app, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), SSEPoll: 20 * time.Millisecond, SSEMaxDuration: 200 * time.Millisecond}
	srv := httptest.NewServer(short.Handler())
	defer srv.Close()
	got = waitEnd(t, e.sse(t, srv.URL, "dev", "/v1/projects/demo-order/campaigns/"+cid+"/events"), 10*time.Second)
	if !slices.Contains(got, "event: reconnect") {
		t.Fatalf("stream lifetime not enforced: %v", got)
	}
}

// RL-FR-29: every routed /v1 operation is documented in openapi.yaml.
func TestRoutesDocumented(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(OpenAPI, &spec); err != nil {
		t.Fatal(err)
	}
	s := &Server{App: &app.App{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.Handler().(chi.Routes)
	walked := 0
	err := chi.Walk(h, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		p, ok := strings.CutPrefix(route, "/v1")
		if !ok || p == "/openapi.yaml" {
			return nil
		}
		if p != "/" {
			p = strings.TrimSuffix(p, "/")
		}
		walked++
		if _, ok := spec.Paths[p][strings.ToLower(method)]; !ok {
			t.Errorf("route %s %s is not in openapi.yaml", method, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if walked < 40 {
		t.Fatalf("walked only %d routes", walked)
	}
}

// RL-FR-26, RL-FR-27, RL-FR-29: a revoked bundle is never served. Metadata, manifest and download
// answer 409 CONFLICT whose problem keeps the revocation reason (detail and fields.revoked), and
// openapi.yaml documents that 409 for each of these operations.
func TestRevokedBundleNotServed(t *testing.T) {
	e := setup(t)
	resp, m := e.do(t, "owner", "POST", "/v1/projects", map[string]any{"id": "demo-order", "name": "Demo", "registryPath": "../../examples/warehouse"})
	expect(t, resp, m, 201)
	resp, m = e.do(t, "owner", "PUT", "/v1/projects/demo-order/members/dev@example.test", map[string]any{"role": "developer"})
	expect(t, resp, m, 200)
	const reason = "campaign verdict changed to INCONCLUSIVE after packaging"
	br := campaign.BundleRecord{ID: "bdl_revoked", Campaign: "cmp_x", Candidate: "c1", Digest: "sha256:" + strings.Repeat("0", 64),
		Manifest: bundle.Manifest{Verdict: "TESTED_PASS"}, Revoked: reason}
	rec, err := storage.NewRecord(storage.KindBundle, "demo-order", br.ID, br)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.app.Store.Put(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "/manifest", "/download"} {
		resp, m = e.do(t, "dev", "GET", "/v1/projects/demo-order/bundles/"+br.ID+suffix, nil)
		expect(t, resp, m, 409)
		if m["code"] != "CONFLICT" || !strings.Contains(m["detail"].(string), "revoked") || !strings.Contains(m["detail"].(string), reason) {
			t.Fatalf("%s: problem lost the revocation reason: %v", suffix, m)
		}
		if f, _ := m["fields"].(map[string]any); f == nil || f["revoked"] != reason {
			t.Fatalf("%s: fields.revoked missing: %v", suffix, m)
		}
	}

	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]any `yaml:"responses"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(OpenAPI, &spec); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/projects/{project}/bundles/{bundle}", "/projects/{project}/bundles/{bundle}/manifest", "/projects/{project}/bundles/{bundle}/download"} {
		if _, ok := spec.Paths[p]["get"].Responses["409"]; !ok {
			t.Errorf("openapi.yaml: GET %s does not document the 409 revoked response", p)
		}
	}
}
