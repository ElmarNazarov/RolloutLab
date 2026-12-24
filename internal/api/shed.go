package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// DefaultMaxInFlight bounds the requests one API process serves at the same time (RL-NFR-08 load
// shedding, specification 17.4 queues/load shed). Set per process (ROLLOUTLAB_MAX_INFLIGHT_REQUESTS).
const DefaultMaxInFlight = 256

// ShedRetryAfter is the Retry-After hint of a request shed because the server was busy.
const ShedRetryAfter = 5 * time.Second

func (s *Server) maxInFlight() int {
	switch {
	case s.MaxInFlight < 0:
		return 0
	case s.MaxInFlight == 0:
		return DefaultMaxInFlight
	default:
		return s.MaxInFlight
	}
}

// exemptFromShedding: health checks must answer while the server is busy (a probe failing under load
// would restart a healthy pod), and SSE event streams are long-lived (bounded by SSEMaxDuration) and
// would otherwise hold slots for their whole duration.
func exemptFromShedding(r *http.Request) bool {
	if r.URL.Path == "/healthz" {
		return true
	}
	return r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/projects/") && strings.HasSuffix(r.URL.Path, "/events")
}

// Shed wraps next with a bound on concurrently served requests: a request beyond it is answered at
// once with 503 problem+json (code RESOURCE_LIMIT, fields reason=server_busy, maxInFlight,
// retryAfterSeconds) and a Retry-After header, and OnShed is called with "in_flight_limit". Nothing
// waits in an unbounded queue. serve wraps the whole mux (API, /mcp, webhooks) with it.
func (s *Server) Shed(next http.Handler) http.Handler {
	limit := s.maxInFlight()
	if limit == 0 {
		return next
	}
	slots := make(chan struct{}, limit)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if exemptFromShedding(r) {
			next.ServeHTTP(w, r)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			next.ServeHTTP(w, r)
		default:
			if s.OnShed != nil {
				s.OnShed("in_flight_limit")
			}
			s.shedResponse(w, r, limit)
		}
	})
}

func (s *Server) shedResponse(w http.ResponseWriter, r *http.Request, limit int) {
	id := reqID(r)
	if id == "" {
		id = domain.NewID("req")
		r = r.WithContext(context.WithValue(r.Context(), reqIDKey, id))
	}
	retry := int(ShedRetryAfter.Seconds())
	p := Problem{Type: "https://rolloutlab.io/problems/resource_limit", Title: string(domain.CodeResourceLimit),
		Status: http.StatusServiceUnavailable, Code: domain.CodeResourceLimit, RequestID: id,
		Detail: "the server is serving its maximum number of concurrent requests; retry after the Retry-After interval",
		Fields: map[string]string{"reason": "server_busy", "maxInFlight": strconv.Itoa(limit), "retryAfterSeconds": strconv.Itoa(retry)}}
	h := w.Header()
	h.Set("X-Request-Id", id)
	h.Set("Retry-After", strconv.Itoa(retry))
	h.Set("Content-Type", "application/problem+json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}
