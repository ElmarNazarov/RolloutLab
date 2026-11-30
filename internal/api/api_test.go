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
	"strings"
	"testing"
	"time"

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
	s := &Server{App: a, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	e := &env{srv: httptest.NewServer(s.Handler()), eng: eng, tokens: map[string]string{}}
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
	if m["verdict"] != "MODEL_ONLY" || m["gate"].(map[string]any)["exitCode"].(float64) != 4 {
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
	resp, m = e.do(t, "", "GET", "/v1/openapi.yaml", nil)
	expect(t, resp, m, 200)
}
