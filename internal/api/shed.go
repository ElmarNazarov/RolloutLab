package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// DefaultMaxInFlight bounds the requests one API process serves at the same time (RL-NFR-08 load
// shedding, specification 17.4 queues/load shed). Set per process (ROLLOUTLAB_MAX_INFLIGHT_REQUESTS).
const DefaultMaxInFlight = 256

// ShedRetryAfter is the Retry-After hint of a request shed because the server was busy.
const ShedRetryAfter = 5 * time.Second

// DefaultBodyReadTimeout bounds reading one request body (ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS).
const DefaultBodyReadTimeout = 120 * time.Second

func (s *Server) bodyReadTimeout() time.Duration {
	switch {
	case s.BodyReadTimeout < 0:
		return 0
	case s.BodyReadTimeout == 0:
		return DefaultBodyReadTimeout
	default:
		return s.BodyReadTimeout
	}
}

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
// would otherwise hold slots for their whole duration. Only a request the events handler answers as
// a stream is exempt: the same path answered as JSON is an ordinary one-shot request.
func exemptFromShedding(r *http.Request) bool {
	if r.URL.Path == "/healthz" {
		return true
	}
	return r.Method == http.MethodGet && isEventsPath(r.URL.Path) && wantsEventStream(r)
}

// isEventsPath matches /v1/projects/{project}/campaigns/{campaign}/events (the events route).
func isEventsPath(p string) bool {
	seg := strings.Split(p, "/")
	return len(seg) == 7 && seg[0] == "" && seg[1] == "v1" && seg[2] == "projects" && seg[3] != "" &&
		seg[4] == "campaigns" && seg[5] != "" && seg[6] == "events"
}

// wantsEventStream is how the events handler chooses SSE over a JSON page; exemptFromShedding uses
// the same test so a JSON request cannot pass as a stream.
func wantsEventStream(r *http.Request) bool {
	return r.URL.Query().Get("format") != "json" && strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

// limitBodyRead sets a read deadline on the connection (or HTTP/2 stream) for reading the request
// body, so a client that sends its headers and then trickles the body cannot hold an in-flight slot
// indefinitely: the handler's body read fails with a timeout, the handler returns and the slot is
// freed. The deadline is cleared once the body has been read to its end, so a handler that keeps
// working afterwards is unaffected (otherwise the server's background read would hit the deadline
// and cancel the request context). Requests without a body (SSE streams, other GETs) get no
// deadline; the server resets the connection's read deadline before the next request on it.
func limitBodyRead(w http.ResponseWriter, r *http.Request, d time.Duration) {
	if d <= 0 || r.Body == nil || r.Body == http.NoBody {
		return
	}
	rc := http.NewResponseController(w)
	if rc.SetReadDeadline(time.Now().Add(d)) != nil {
		return // not supported by this ResponseWriter (tests with a recorder)
	}
	r.Body = &deadlineBody{ReadCloser: r.Body, rc: rc}
}

type deadlineBody struct {
	io.ReadCloser
	rc   *http.ResponseController
	once sync.Once
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.once.Do(func() { _ = b.rc.SetReadDeadline(time.Time{}) })
	}
	return n, err
}

// Shed wraps next with a bound on concurrently served requests: a request beyond it is answered at
// once with 503 problem+json (code RESOURCE_LIMIT, fields reason=server_busy, maxInFlight,
// retryAfterSeconds) and a Retry-After header, and OnShed is called with "in_flight_limit". Nothing
// waits in an unbounded queue. serve wraps the whole mux (API, /mcp, webhooks) with it. Reading the
// body of an admitted request is bounded by BodyReadTimeout (limitBodyRead), so slow clients cannot
// hold every slot.
func (s *Server) Shed(next http.Handler) http.Handler {
	limit, bodyTimeout := s.maxInFlight(), s.bodyReadTimeout()
	if limit == 0 {
		if bodyTimeout == 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !exemptFromShedding(r) {
				limitBodyRead(w, r, bodyTimeout)
			}
			next.ServeHTTP(w, r)
		})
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
			limitBodyRead(w, r, bodyTimeout)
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
