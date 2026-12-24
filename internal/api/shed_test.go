package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RL-NFR-08 load shedding: beyond MaxInFlight concurrent requests the server answers at once with 503
// problem+json (RESOURCE_LIMIT, reason server_busy) and Retry-After, instead of queueing without bound.
// Health checks are never shed, and a freed slot serves again.
func TestShedBeyondInFlightLimit(t *testing.T) {
	var mu sync.Mutex
	var shed []string
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), MaxInFlight: 1,
		OnShed: func(reason string) { mu.Lock(); shed = append(shed, reason); mu.Unlock() }}
	entered, release := make(chan struct{}), make(chan struct{})
	h := s.Shed(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(entered)
			<-release
		}
		w.WriteHeader(http.StatusOK)
	}))
	done := make(chan int)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/slow", nil))
		done <- rec.Code
	}()
	<-entered

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/projects/p/releases/r/campaigns", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("over the limit: status %d Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	var p Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if p.Status != 503 || p.Code != domain.CodeResourceLimit || p.Fields["reason"] != "server_busy" || p.Fields["maxInFlight"] != "1" || p.RequestID == "" {
		t.Fatalf("problem %+v", p)
	}
	for _, path := range []string{"/healthz", "/v1/projects/p/campaigns/c/events"} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Accept", "text/event-stream")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s shed while the server is busy: %d", path, rec.Code)
		}
	}
	close(release)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("admitted request: %d", code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/projects", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("after the slot was freed: %d", rec.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(shed) != 1 || shed[0] != "in_flight_limit" {
		t.Fatalf("shed reasons %v", shed)
	}
}

// MaxInFlight 0 uses the default bound; a negative value turns the bound off.
func TestShedLimitDefaults(t *testing.T) {
	if (&Server{}).maxInFlight() != DefaultMaxInFlight {
		t.Fatal("default bound")
	}
	if (&Server{MaxInFlight: -1}).maxInFlight() != 0 {
		t.Fatal("negative MaxInFlight must turn shedding off")
	}
	s := &Server{MaxInFlight: -1}
	h := s.Shed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/projects", nil))
	if rec.Code != 204 {
		t.Fatalf("unbounded server: %d", rec.Code)
	}
}

// A refusal scoped to the whole server (the global campaign backlog) is 503 with Retry-After; the
// per-project backlog stays 429 (TestOverloadProblemCarriesQueueStatus).
func TestServerScopedResourceLimitIs503(t *testing.T) {
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	err := &domain.Error{Code: domain.CodeResourceLimit, Message: "global backlog full",
		Fields: map[string]string{"scope": "server", "queuedGlobal": "200", "globalQueueLimit": "200", "retryAfterSeconds": "30"}}
	s.problem(rec, httptest.NewRequest("POST", "/v1/projects/p/releases/r/campaigns", nil), err)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "30" {
		t.Fatalf("status %d Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	var p Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Status != 503 || p.Code != domain.CodeResourceLimit {
		t.Fatalf("problem %+v err %v", p, err)
	}
}
