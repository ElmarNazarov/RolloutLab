package api

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// RL-NFR-08 load shedding: a client that sends its headers and then trickles the body must not hold
// an in-flight slot indefinitely (with ROLLOUTLAB_MAX_INFLIGHT_REQUESTS such connections would shed
// every other request). The body read deadline cuts it off and the slot is freed.
func TestShedCutsOffTricklingBody(t *testing.T) {
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), MaxInFlight: 1, BodyReadTimeout: 200 * time.Millisecond}
	readErr := make(chan error, 1)
	srv := httptest.NewServer(s.Shed(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, err := io.ReadAll(r.Body)
			readErr <- err
			if err != nil {
				w.WriteHeader(http.StatusRequestTimeout)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})))
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "POST /v1/projects/p/bundles HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 100000\r\n\r\n{"); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() { // one byte every 20 ms: the connection never goes idle, the body never completes
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if _, err := conn.Write([]byte(" ")); err != nil {
					return
				}
			}
		}
	}()

	// While the body trickles inside the deadline it holds the only slot.
	time.Sleep(50 * time.Millisecond)
	if code := get(t, srv.URL+"/v1/projects", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("second request while the slot is held: %d", code)
	}
	select {
	case err := <-readErr:
		var ne net.Error
		if err == nil || !(errors.As(err, &ne) && ne.Timeout() || errors.Is(err, os.ErrDeadlineExceeded)) {
			t.Fatalf("trickling body read: %v, want a deadline error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("trickling body was never cut off: it holds the in-flight slot indefinitely")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		code := get(t, srv.URL+"/v1/projects", nil)
		if code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot not freed after the trickling body was cut off: %d", code)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The body read deadline bounds only reading the request body: an SSE event stream (no body, exempt
// from shedding), a handler that keeps working after it read its body, and an upload that keeps
// arriving at a steady rate within the deadline all outlive or pass it unharmed.
func TestBodyDeadlineSparesStreamsAndCompletedBodies(t *testing.T) {
	const timeout = 150 * time.Millisecond
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), MaxInFlight: 4, BodyReadTimeout: timeout}
	srv := httptest.NewServer(s.Shed(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			for i := 0; i < 10; i++ { // 10 x 50 ms: more than three times the deadline
				fmt.Fprintf(w, "id: %d\ndata: x\n\n", i)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
			fmt.Fprint(w, "event: finished\ndata: {}\n\n")
		case r.URL.Path == "/v1/slow-after-body":
			if _, err := io.ReadAll(r.Body); err != nil {
				w.WriteHeader(http.StatusRequestTimeout)
				return
			}
			select {
			case <-r.Context().Done():
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			case <-time.After(3 * timeout):
			}
			w.WriteHeader(http.StatusOK)
		default: // upload
			n, err := io.Copy(io.Discard, r.Body)
			if err != nil {
				w.WriteHeader(http.StatusRequestTimeout)
				return
			}
			fmt.Fprint(w, n)
		}
	})))
	defer srv.Close()

	req, _ := http.NewRequest("GET", srv.URL+"/v1/projects/p/campaigns/c/events", nil)
	req.Header.Set("Accept", "text/event-stream")
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || !strings.Contains(string(body), "id: 9") || !strings.Contains(string(body), "event: finished") {
		t.Fatalf("SSE stream cut short after %v: err %v body %q", time.Since(start), err, body)
	}
	if time.Since(start) < 2*timeout {
		t.Fatalf("stream ended after %v: it did not outlive the body deadline", time.Since(start))
	}

	resp, err = http.Post(srv.URL+"/v1/slow-after-body", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("handler working past the deadline after reading its body: %d", resp.StatusCode)
	}

	// 1 MiB in 8 chunks over ~80 ms: inside the deadline, accepted whole.
	pr, pw := io.Pipe()
	go func() {
		chunk := bytes.Repeat([]byte("a"), 128<<10)
		for i := 0; i < 8; i++ {
			_, _ = pw.Write(chunk)
			time.Sleep(10 * time.Millisecond)
		}
		_ = pw.Close()
	}()
	resp, err = http.Post(srv.URL+"/v1/projects/p/bundles", "application/octet-stream", pr)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != fmt.Sprint(8*128<<10) {
		t.Fatalf("steady upload: %d %q", resp.StatusCode, b)
	}
}

// Only real SSE streams are exempt from shedding: the events path answered as JSON (?format=json, or
// no Accept: text/event-stream) is an ordinary one-shot request and counts against the limit, exactly
// as the events handler decides between SSE and JSON (wantsEventStream).
func TestShedExemptsOnlyEventStreams(t *testing.T) {
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), MaxInFlight: 1}
	entered, release := make(chan struct{}), make(chan struct{})
	h := s.Shed(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(entered)
			<-release
		}
		w.WriteHeader(http.StatusOK)
	}))
	go h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/slow", nil))
	<-entered
	defer close(release)

	const events = "/v1/projects/p/campaigns/c/events"
	for _, tc := range []struct {
		method, target, accept string
		want                   int
	}{
		{"GET", events, "text/event-stream", http.StatusOK},
		{"GET", events + "?after=3", "text/event-stream", http.StatusOK},
		{"GET", events + "?format=json", "text/event-stream", http.StatusServiceUnavailable},
		{"GET", events + "?format=json", "", http.StatusServiceUnavailable},
		{"GET", events, "", http.StatusServiceUnavailable},
		{"GET", events, "application/json", http.StatusServiceUnavailable},
		{"POST", events, "text/event-stream", http.StatusServiceUnavailable},
		{"GET", "/v1/projects/p/other/events", "text/event-stream", http.StatusServiceUnavailable},
		{"GET", "/healthz", "", http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s %s Accept %q: %d, want %d", tc.method, tc.target, tc.accept, rec.Code, tc.want)
		}
	}
}

// BodyReadTimeout 0 uses the default; a negative value turns the deadline off.
func TestBodyReadTimeoutDefaults(t *testing.T) {
	if (&Server{}).bodyReadTimeout() != DefaultBodyReadTimeout {
		t.Fatal("default body read timeout")
	}
	if (&Server{BodyReadTimeout: -1}).bodyReadTimeout() != 0 {
		t.Fatal("negative BodyReadTimeout must turn the deadline off")
	}
}

func get(t *testing.T, url string, hdr map[string]string) int {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, bufio.NewReader(resp.Body))
	resp.Body.Close()
	return resp.StatusCode
}
