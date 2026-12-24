// Package api is the versioned REST surface (/v1) with problem+json errors, request ids, opaque
// cursors, idempotency keys, per-entity authorization and SSE event streams (§9, §17.1).
package api

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/integrations"
)

//go:embed openapi.yaml
var OpenAPI []byte

// MaxJSONBody caps request bodies (bundles have their own cap).
const MaxJSONBody = 1 << 20

type Server struct {
	App     *app.App
	Log     *slog.Logger
	Webhook http.Handler // optional integrations receiver
	// SSEMaxDuration caps one event stream; clients reconnect with Last-Event-ID (0: 30 minutes).
	SSEMaxDuration time.Duration
	// SSEPoll is the event poll (and credential re-check) interval (0: 1 second).
	SSEPoll time.Duration
	// MaxInFlight bounds concurrently served requests in Shed (0: DefaultMaxInFlight; negative: no
	// bound). OnShed, when set, is called for every shed request with its reason (metrics).
	MaxInFlight int
	OnShed      func(reason string)
	// BodyReadTimeout bounds reading one request body in Shed, so a client trickling its body cannot
	// hold an in-flight slot indefinitely (0: DefaultBodyReadTimeout; negative: no deadline).
	BodyReadTimeout time.Duration
}

type ctxKey string

const reqIDKey ctxKey = "request_id"

// Problem is an RFC 9457 problem document with RolloutLab fields.
type Problem struct {
	Type      string            `json:"type"`
	Title     string            `json:"title"`
	Status    int               `json:"status"`
	Code      domain.Code       `json:"code"`
	Detail    string            `json:"detail"`
	RequestID string            `json:"request_id"`
	Fields    map[string]string `json:"fields,omitempty"`
}

// ProblemStatus is the HTTP status of a problem document with this code (docs/reference/api.md).
func ProblemStatus(code domain.Code) int { return status(code) }

// ProblemType is the RFC 9457 type URI of a problem document with this code.
func ProblemType(code domain.Code) string {
	return "https://rolloutlab.io/problems/" + strings.ToLower(string(code))
}

func status(code domain.Code) int {
	switch code {
	case domain.CodeInvalidInput:
		return http.StatusUnprocessableEntity
	case domain.CodePolicyDenied:
		return http.StatusForbidden
	case domain.CodeApprovalRequired:
		return http.StatusConflict
	case domain.CodeConflict:
		return http.StatusConflict
	case domain.CodeResourceLimit:
		return http.StatusTooManyRequests
	case domain.CodeUnsupported:
		return http.StatusNotImplemented
	case domain.CodeInconclusive:
		return http.StatusUnprocessableEntity
	case domain.CodeNotFound:
		return http.StatusNotFound
	case domain.CodeUnauthenticated:
		return http.StatusUnauthorized
	}
	return http.StatusInternalServerError
}

func (s *Server) problem(w http.ResponseWriter, r *http.Request, err error) {
	code := domain.CodeOf(err)
	if code == "" {
		code = domain.CodeInternal
	}
	p := Problem{Type: ProblemType(code), Title: string(code), Status: status(code),
		Code: code, Detail: err.Error(), RequestID: reqID(r)}
	var de *domain.Error
	if errors.As(err, &de) {
		p.Detail, p.Fields = de.Message, de.Fields
		// Load shedding (RL-NFR-08): a refusal scoped to the whole server, not to the caller's project
		// (the global campaign backlog), is 503 Service Unavailable; the per-project backlog stays 429.
		if code == domain.CodeResourceLimit && de.Fields["scope"] == "server" {
			p.Status = http.StatusServiceUnavailable
		}
		// Overload (RL-NFR-08): a refused submission tells the client when to retry.
		if n, err := strconv.Atoi(de.Fields["retryAfterSeconds"]); code == domain.CodeResourceLimit && err == nil && n > 0 && n <= 3600 {
			w.Header().Set("Retry-After", strconv.Itoa(n))
		}
	}
	if code == domain.CodeInternal {
		s.Log.Error("internal error", "request_id", p.RequestID, "err", err)
		p.Detail = "internal error; see server logs with the request id"
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

func reqID(r *http.Request) string {
	if v, ok := r.Context().Value(reqIDKey).(string); ok {
		return v
	}
	return ""
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, MaxJSONBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return domain.Wrap(domain.CodeInvalidInput, err, "request body")
	}
	return nil
}

// Handler builds the router.
func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(s.requestID, middleware.Recoverer, s.securityHeaders, s.logRequests)
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	r.Get("/v1/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(OpenAPI)
	})
	if s.Webhook != nil {
		r.Mount("/v1/webhooks", s.Webhook) // authenticated by signature, not bearer
	}
	r.Route("/v1", func(r chi.Router) {
		r.Use(s.authenticate)
		r.Get("/capabilities", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.App.Capabilities(r.Context())) })
		r.Get("/worker-pools", s.workerPools)
		r.Get("/tokens", s.listUserTokens)
		r.Delete("/tokens/{principal}", s.revokeUserToken)
		r.Get("/projects", s.listProjects)
		r.Post("/projects", s.createProject)
		r.Route("/projects/{project}", func(r chi.Router) {
			r.Get("/", s.getProject)
			r.Get("/members", s.listMembers)
			r.Put("/members/{subject}", s.setMember)
			r.Delete("/members/{subject}", s.removeMember)
			r.Get("/tokens", s.listTokens)
			r.Post("/tokens", s.createToken)
			r.Delete("/tokens/{principal}", s.revokeToken)
			r.Post("/tokens/{principal}/rotate", s.rotateToken)
			r.Get("/policies", s.listPolicies)
			r.Get("/sources", s.listSources)
			r.Post("/integrations", s.createIntegration)
			r.Get("/audit", s.audit)
			r.Get("/releases", s.listReleases)
			r.Post("/releases", s.createRelease)
			r.Get("/releases/{release}", s.getRelease)
			r.Post("/releases/{release}/validate", s.validateRelease)
			r.Post("/releases/{release}/campaigns", s.startCampaign)
			r.Get("/campaigns", s.listCampaigns)
			r.Get("/campaigns/{campaign}", s.getCampaign)
			r.Get("/campaigns/{campaign}/events", s.events)
			r.Get("/campaigns/{campaign}/graph", s.graph)
			r.Get("/campaigns/{campaign}/candidates", s.candidates)
			r.Get("/campaigns/{campaign}/coverage", s.coverage)
			r.Get("/campaigns/{campaign}/results", s.results)
			r.Get("/campaigns/{campaign}/gate", s.gate)
			r.Post("/campaigns/{campaign}/cancel", s.cancel)
			r.Post("/campaigns/{campaign}/artifacts:delete", s.deleteArtifacts)
			r.Put("/campaigns/{campaign}/legal-hold", s.legalHold)
			r.Post("/campaigns/{campaign}/resume", s.resume)
			r.Post("/campaigns/{campaign}/approvals", s.approve)
			r.Get("/campaigns/{campaign}/candidates/{candidate}/steps", s.candidatePart("steps"))
			r.Get("/campaigns/{campaign}/candidates/{candidate}/recovery", s.candidatePart("recovery"))
			r.Get("/campaigns/{campaign}/candidates/{candidate}/evidence", s.candidatePart("evidence"))
			r.Get("/campaigns/{campaign}/evidence/{digest}", s.evidence)
			r.Post("/campaigns/{campaign}/candidates/{candidate}/bundle", s.candidateBundle)
			r.Post("/campaigns/{campaign}/candidates/{candidate}/recovery-trials", s.recoveryTrials)
			r.Get("/bundles/{bundle}", s.getBundle)
			r.Get("/bundles/{bundle}/manifest", s.bundleManifest)
			r.Get("/bundles/{bundle}/download", s.downloadBundle)
			r.Post("/bundles/{bundle}/replay", s.replayStored)
			r.Post("/bundles:inspect", s.inspectUpload)
			r.Post("/bundles:replay", s.replayUpload)
		})
	})
	return r
}

func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if len(id) == 0 || len(id) > 64 || strings.ContainsAny(id, "\r\n") {
			id = domain.NewID("req")
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), reqIDKey, id)))
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		// Route pattern only: no raw paths with ids, no payloads (bounded labels).
		pattern := chi.RouteContext(r.Context()).RoutePattern()
		s.Log.Info("http", "request_id", reqID(r), "method", r.Method, "route", pattern, "status", ww.Status(), "ms", time.Since(start).Milliseconds())
	})
}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok {
			s.problem(w, r, domain.E(domain.CodeUnauthenticated, "bearer token required"))
			return
		}
		p, err := s.App.Auth.Authenticate(r.Context(), tok)
		if err != nil {
			s.problem(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	})
}

func pid(r *http.Request) string { return chi.URLParam(r, "project") }

func page(w http.ResponseWriter, items any, next string) {
	writeJSON(w, 200, map[string]any{"items": items, "nextCursor": next})
}

func (s *Server) workerPools(w http.ResponseWriter, r *http.Request) {
	lab := s.App.LabAvailable != nil && s.App.LabAvailable()
	runtime := s.App.LabRuntime
	if runtime == "" {
		runtime = "docker"
	}
	writeJSON(w, 200, map[string]any{"items": []map[string]any{{"id": "local", "runtime": runtime, "available": lab}}})
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	ps, err := s.App.ListProjects(r.Context())
	if err != nil {
		s.problem(w, r, err)
		return
	}
	page(w, ps, "")
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		RegistryPath string `json:"registryPath"`
	}
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	p, err := s.App.CreateProject(r.Context(), in.ID, in.Name, in.RegistryPath)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 201, p)
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.App.GetProject(r.Context(), pid(r))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, p)
}

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	ms, err := s.App.ListMembers(r.Context(), pid(r))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	page(w, ms, "")
}

func (s *Server) setMember(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Role auth.Role `json:"role"`
	}
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	if err := s.App.SetMember(r.Context(), pid(r), chi.URLParam(r, "subject"), in.Role); err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"subject": chi.URLParam(r, "subject"), "role": in.Role})
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	if err := s.App.RemoveMember(r.Context(), pid(r), chi.URLParam(r, "subject")); err != nil {
		s.problem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name       string   `json:"name"`
		Scopes     []string `json:"scopes"`
		TTLSeconds int      `json:"ttlSeconds"`
	}
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	ttl := time.Duration(in.TTLSeconds) * time.Second
	if ttl <= 0 || ttl > 90*24*time.Hour {
		ttl = 30 * 24 * time.Hour
	}
	tok, p, err := s.App.CreateServiceToken(r.Context(), pid(r), in.Name, in.Scopes, ttl)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 201, map[string]any{"token": tok, "principal": p, "note": "shown once; store it in your CI secret manager"})
}

// rotateToken replaces a service token; the old one keeps working for graceSeconds (RL-FR-01).
func (s *Server) rotateToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		GraceSeconds int `json:"graceSeconds"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			s.problem(w, r, err)
			return
		}
	}
	tok, p, err := s.App.RotateServiceToken(r.Context(), pid(r), chi.URLParam(r, "principal"), time.Duration(in.GraceSeconds)*time.Second)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 201, map[string]any{"token": tok, "principal": p, "note": "shown once; store it in your CI secret manager"})
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	items, err := s.App.ListServiceTokens(r.Context(), pid(r))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	page(w, items, "")
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	if err := s.App.RevokeServiceToken(r.Context(), pid(r), chi.URLParam(r, "principal")); err != nil {
		s.problem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listUserTokens lists user (global) tokens: the caller's own, or all for an installation
// admin (RL-FR-01).
func (s *Server) listUserTokens(w http.ResponseWriter, r *http.Request) {
	items, err := s.App.ListUserTokens(r.Context())
	if err != nil {
		s.problem(w, r, err)
		return
	}
	page(w, items, "")
}

func (s *Server) revokeUserToken(w http.ResponseWriter, r *http.Request) {
	if err := s.App.RevokeUserToken(r.Context(), chi.URLParam(r, "principal")); err != nil {
		s.problem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listPolicies(w http.ResponseWriter, r *http.Request) {
	items, err := s.App.ListPolicies(r.Context(), pid(r))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	page(w, items, "")
}

func (s *Server) listSources(w http.ResponseWriter, r *http.Request) {
	items, err := s.App.ListSources(r.Context(), pid(r))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	page(w, items, "")
}

func (s *Server) audit(w http.ResponseWriter, r *http.Request) {
	items, next, err := s.App.Audit(r.Context(), pid(r), r.URL.Query().Get("cursor"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	page(w, items, next)
}

func (s *Server) listReleases(w http.ResponseWriter, r *http.Request) {
	items, next, err := s.App.ListReleases(r.Context(), pid(r), r.URL.Query().Get("cursor"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	page(w, items, next)
}

func (s *Server) createRelease(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SpecFile string `json:"specFile"`
	}
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	rel, err := s.App.CreateRelease(r.Context(), pid(r), in.SpecFile)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 201, rel)
}

func (s *Server) getRelease(w http.ResponseWriter, r *http.Request) {
	rel, err := s.App.GetRelease(r.Context(), pid(r), chi.URLParam(r, "release"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, rel)
}

func (s *Server) validateRelease(w http.ResponseWriter, r *http.Request) {
	v, err := s.App.ValidateRelease(r.Context(), pid(r), chi.URLParam(r, "release"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) startCampaign(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode string `json:"mode"`
	}
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) > 200 {
		s.problem(w, r, domain.E(domain.CodeInvalidInput, "Idempotency-Key too long"))
		return
	}
	if key != "" {
		// Scope the key by release + body so a different body with the same key is a conflict.
		key = chi.URLParam(r, "release") + ":" + key
	}
	c, created, err := s.App.StartCampaign(r.Context(), pid(r), chi.URLParam(r, "release"), campaign.Options{Mode: in.Mode, IdempotencyKey: key})
	if err != nil {
		s.problem(w, r, err)
		return
	}
	code := 200
	if created {
		code = 201
	}
	w.Header().Set("Location", fmt.Sprintf("/v1/projects/%s/campaigns/%s", c.Project, c.ID))
	writeJSON(w, code, c)
}

func (s *Server) listCampaigns(w http.ResponseWriter, r *http.Request) {
	items, next, err := s.App.ListCampaigns(r.Context(), pid(r), r.URL.Query().Get("state"), r.URL.Query().Get("cursor"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	page(w, items, next)
}

func (s *Server) getCampaign(w http.ResponseWriter, r *http.Request) {
	c, err := s.App.GetCampaign(r.Context(), pid(r), chi.URLParam(r, "campaign"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, c)
}

// events streams campaign events as SSE (id = seq; Last-Event-ID resumes) or JSON with ?format=json.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	project, id := pid(r), chi.URLParam(r, "campaign")
	after, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	if v := r.URL.Query().Get("after"); v != "" {
		after, _ = strconv.ParseInt(v, 10, 64)
	}
	if !wantsEventStream(r) {
		evs, err := s.App.Events(ctx, project, id, after, 500)
		if err != nil {
			s.problem(w, r, err)
			return
		}
		page(w, evs, "")
		return
	}
	if _, err := s.App.Events(ctx, project, id, after, 1); err != nil {
		s.problem(w, r, err)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		s.problem(w, r, domain.E(domain.CodeUnsupported, "streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	poll, maxDur := s.SSEPoll, s.SSEMaxDuration
	if poll <= 0 {
		poll = time.Second
	}
	if maxDur <= 0 {
		maxDur = 30 * time.Minute
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	deadline := time.NewTimer(maxDur)
	defer deadline.Stop()
	idle := 0
	for {
		// Authorization is re-checked on every poll: App.Events -> Auth.Authorize re-reads the
		// principal record, so revocation and token expiry end open streams (RL-FR-01).
		evs, err := s.App.Events(ctx, project, id, after, 200)
		if err != nil {
			fmt.Fprintf(w, "event: error\ndata: %q\n\n", domain.CodeOf(err))
			fl.Flush()
			return
		}
		for _, ev := range evs {
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, b)
			after = ev.Seq
			if ev.Type == "finished" {
				fl.Flush()
				return
			}
		}
		if len(evs) == 0 {
			idle++
			if idle%15 == 0 {
				fmt.Fprint(w, ": keepalive\n\n")
			}
		}
		fl.Flush()
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			// Bounded stream lifetime: the client reconnects with Last-Event-ID and is re-authenticated.
			fmt.Fprint(w, "event: reconnect\ndata: \"stream lifetime reached\"\n\n")
			fl.Flush()
			return
		case <-tick.C:
		}
	}
}

func (s *Server) graph(w http.ResponseWriter, r *http.Request) {
	g, err := s.App.Graph(r.Context(), pid(r), chi.URLParam(r, "campaign"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(g)
}

func (s *Server) result(w http.ResponseWriter, r *http.Request) (*campaign.Result, bool) {
	res, err := s.App.Result(r.Context(), pid(r), chi.URLParam(r, "campaign"))
	if err != nil {
		s.problem(w, r, err)
		return nil, false
	}
	return res, true
}

func (s *Server) candidates(w http.ResponseWriter, r *http.Request) {
	if res, ok := s.result(w, r); ok {
		page(w, res.Candidates, "")
	}
}

func (s *Server) coverage(w http.ResponseWriter, r *http.Request) {
	if res, ok := s.result(w, r); ok {
		writeJSON(w, 200, res.Coverage)
	}
}

func (s *Server) results(w http.ResponseWriter, r *http.Request) {
	if res, ok := s.result(w, r); ok {
		writeJSON(w, 200, res)
	}
}

// gate reports the strict gate of a campaign (app.Gate): passed only for a COMPLETED TESTED_PASS
// campaign with a passing stored gate (RL-FR-22, RL-FR-28).
func (s *Server) gate(w http.ResponseWriter, r *http.Request) {
	g, err := s.App.Gate(r.Context(), pid(r), chi.URLParam(r, "campaign"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"state": g.State, "verdict": g.Verdict, "passed": g.Passed, "exitCode": g.ExitCode,
		"gate": g.Gate, "selectedCandidate": g.SelectedCandidate, "resultVersion": g.ResultVersion})
}

func (s *Server) candidatePart(part string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		res, ok := s.result(w, r)
		if !ok {
			return
		}
		id := chi.URLParam(r, "candidate")
		for _, c := range res.Candidates {
			if c.ID != id {
				continue
			}
			switch part {
			case "steps":
				writeJSON(w, 200, map[string]any{"id": c.ID, "actions": c.Actions, "steps": c.Steps, "firstIrreversibleIndex": c.FirstIrreversibleIdx, "modelRecoveryBoundary": c.ModelRecoveryBoundary})
			case "recovery":
				writeJSON(w, 200, map[string]any{"id": c.ID, "recovery": c.Recovery})
			default:
				writeJSON(w, 200, map[string]any{"id": c.ID, "runs": c.Runs, "counterexample": c.Counterexample})
			}
			return
		}
		s.problem(w, r, domain.E(domain.CodeNotFound, "candidate not found"))
	}
}

func (s *Server) evidence(w http.ResponseWriter, r *http.Request) {
	b, err := s.App.Evidence(r.Context(), pid(r), chi.URLParam(r, "campaign"), chi.URLParam(r, "digest"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	c, err := s.App.Cancel(r.Context(), pid(r), chi.URLParam(r, "campaign"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 202, c)
}

// deleteArtifacts deletes a finished campaign's evidence (RL-FR-34).
func (s *Server) deleteArtifacts(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason string `json:"reason"`
	}
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	c, err := s.App.DeleteArtifacts(r.Context(), pid(r), chi.URLParam(r, "campaign"), in.Reason)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, c)
}

// legalHold places or releases a legal hold on a campaign's artifacts (RL-FR-34).
func (s *Server) legalHold(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Hold   bool   `json:"hold"`
		Reason string `json:"reason"`
	}
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	c, err := s.App.SetLegalHold(r.Context(), pid(r), chi.URLParam(r, "campaign"), in.Hold, in.Reason)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, c)
}

func (s *Server) resume(w http.ResponseWriter, r *http.Request) {
	c, err := s.App.Resume(r.Context(), pid(r), chi.URLParam(r, "campaign"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 202, c)
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Resource string `json:"resource"`
		Digest   string `json:"digest"`
		Comment  string `json:"comment"`
	}
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	c, err := s.App.Approve(r.Context(), pid(r), chi.URLParam(r, "campaign"), in.Resource, in.Digest, in.Comment)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, c)
}

// recoveryTrials starts on-demand recovery trials for a candidate (Master §9, RL-FR-29).
func (s *Server) recoveryTrials(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Checkpoints []int `json:"checkpoints"`
	}
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) > 200 {
		s.problem(w, r, domain.E(domain.CodeInvalidInput, "Idempotency-Key too long"))
		return
	}
	cid, cand := chi.URLParam(r, "campaign"), chi.URLParam(r, "candidate")
	if key != "" {
		key = "trial:" + cid + ":" + cand + ":" + key
	}
	c, created, err := s.App.StartRecoveryTrials(r.Context(), pid(r), cid, cand, in.Checkpoints, key)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	code := 200
	if created {
		code = 201
	}
	w.Header().Set("Location", fmt.Sprintf("/v1/projects/%s/campaigns/%s", c.Project, c.ID))
	writeJSON(w, code, c)
}

func (s *Server) candidateBundle(w http.ResponseWriter, r *http.Request) {
	c, err := s.App.GetCampaign(r.Context(), pid(r), chi.URLParam(r, "campaign"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	if c.BundleID == "" {
		s.problem(w, r, domain.E(domain.CodeConflict, "campaign has no bundle yet (state %s)", c.State))
		return
	}
	br, _, err := s.App.GetBundle(r.Context(), pid(r), c.BundleID, false)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	if br.Candidate != chi.URLParam(r, "candidate") {
		s.problem(w, r, domain.E(domain.CodeUnsupported, "bundles are produced for the selected candidate %s", br.Candidate))
		return
	}
	writeJSON(w, 200, br)
}

func (s *Server) getBundle(w http.ResponseWriter, r *http.Request) {
	br, _, err := s.App.GetBundle(r.Context(), pid(r), chi.URLParam(r, "bundle"), false)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, br)
}

func (s *Server) bundleManifest(w http.ResponseWriter, r *http.Request) {
	br, _, err := s.App.GetBundle(r.Context(), pid(r), chi.URLParam(r, "bundle"), false)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, br.Manifest)
}

func (s *Server) downloadBundle(w http.ResponseWriter, r *http.Request) {
	br, b, err := s.App.GetBundle(r.Context(), pid(r), chi.URLParam(r, "bundle"), true)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, br.ID))
	w.Header().Set("Digest", "sha-256="+br.Digest)
	_, _ = w.Write(b)
}

func readUpload(r *http.Request) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, bundle.MaxBundleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > bundle.MaxBundleBytes {
		return nil, domain.E(domain.CodeResourceLimit, "bundle too large")
	}
	return b, nil
}

func (s *Server) inspectUpload(w http.ResponseWriter, r *http.Request) {
	b, err := readUpload(r)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	rep, err := s.App.InspectBundle(r.Context(), pid(r), b)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 200, rep)
}

func (s *Server) replayUpload(w http.ResponseWriter, r *http.Request) {
	b, err := readUpload(r)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	c, rep, err := s.App.Replay(r.Context(), pid(r), b)
	if err != nil {
		if rep != nil && !rep.Valid {
			writeJSON(w, 422, map[string]any{"code": domain.CodeInvalidInput, "report": rep, "request_id": reqID(r)})
			return
		}
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 201, c)
}

func (s *Server) replayStored(w http.ResponseWriter, r *http.Request) {
	c, _, err := s.App.ReplayStored(r.Context(), pid(r), chi.URLParam(r, "bundle"))
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 201, c)
}

func (s *Server) createIntegration(w http.ResponseWriter, r *http.Request) {
	var in integrations.Integration
	if err := decode(r, &in); err != nil {
		s.problem(w, r, err)
		return
	}
	in.Project = pid(r)
	out, err := integrations.Register(r.Context(), s.App, in)
	if err != nil {
		s.problem(w, r, err)
		return
	}
	writeJSON(w, 201, map[string]any{"integration": out, "webhookPath": "/v1/webhooks/" + out.Project + "/" + out.ID})
}
