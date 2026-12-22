package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RL-NFR-08: overload returns budget status. A refused submission is HTTP 429 problem+json with
// code RESOURCE_LIMIT, the queue fields and a Retry-After header.
func TestOverloadProblemCarriesQueueStatus(t *testing.T) {
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	err := &domain.Error{Code: domain.CodeResourceLimit, Message: "backlog full",
		Fields: map[string]string{"queued": "20", "queueLimit": "20", "running": "2", "retryAfterSeconds": "30"}}
	s.problem(rec, httptest.NewRequest("POST", "/v1/projects/p/releases/r/campaigns", nil), err)
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "30" {
		t.Fatalf("status %d Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	var p Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if p.Code != domain.CodeResourceLimit || p.Fields["queueLimit"] != "20" || p.Fields["queued"] != "20" {
		t.Fatalf("problem %+v", p)
	}
	// A retry hint that is not a small positive integer is never echoed into a header.
	rec = httptest.NewRecorder()
	s.problem(rec, httptest.NewRequest("GET", "/", nil), &domain.Error{Code: domain.CodeResourceLimit, Message: "x", Fields: map[string]string{"retryAfterSeconds": "1\r\nX: y"}})
	if rec.Header().Get("Retry-After") != "" {
		t.Fatalf("Retry-After %q", rec.Header().Get("Retry-After"))
	}
}
