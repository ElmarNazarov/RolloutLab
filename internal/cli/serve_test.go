package cli

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// serve binds one listener per resolved control address (lab.ControlListeners, RL-FR-11,
// RL-NFR-12): every listener serves the API and a cancelled context drains all of them.
func TestServeListenersServesAllAndShutsDown(t *testing.T) {
	var lns []net.Listener
	for range 2 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns = append(lns, ln)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }), ReadHeaderTimeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveListeners(ctx, hs, lns, "", "") }()
	cl := &http.Client{Timeout: 5 * time.Second}
	for _, ln := range lns {
		resp, err := cl.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			t.Fatalf("%s not served: %v", ln.Addr(), err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(b) != "ok" {
			t.Fatalf("%s: %q", ln.Addr(), b)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("graceful shutdown reported %v", err)
		}
	case <-time.After(25 * time.Second):
		t.Fatal("serve did not stop on cancellation")
	}
	for _, ln := range lns {
		if c, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
			_ = c.Close()
			t.Errorf("%s still accepting after shutdown", ln.Addr())
		}
	}
}

// A failing listener (here: a TLS key that does not exist) stops serve with an error and closes
// every other listener instead of leaving the API half up.
func TestServeListenersFailureClosesAll(t *testing.T) {
	ok, _ := net.Listen("tcp", "127.0.0.1:0")
	bad, _ := net.Listen("tcp", "127.0.0.1:0")
	hs := &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serveListeners(ctx, hs, []net.Listener{ok, bad}, "/nonexistent/cert.pem", "/nonexistent/key.pem")
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("listener failure not reported")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve kept running after a listener failed")
	}
	if c, err := net.DialTimeout("tcp", ok.Addr().String(), time.Second); err == nil {
		_ = c.Close()
		t.Error("other listener still accepting")
	}
}

// serve --worker and mcp wait for the engine worker to return (graceful lease release and lab
// teardown) before the plane is closed, but never longer than the grace period.
func TestStartWorkerWaitsForWorkWithBoundedGrace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	wait := startWorker(ctx, func(ctx context.Context) {
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond) // afterRun: release lease, tear down lab
		close(finished)
	}, 5*time.Second, nil)
	cancel()
	if !wait() {
		t.Fatal("wait reported a timeout for a worker that returned")
	}
	select {
	case <-finished:
	default:
		t.Fatal("wait returned before the worker finished")
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	stuck := make(chan struct{})
	defer close(stuck)
	wait = startWorker(ctx2, func(context.Context) { <-stuck }, 50*time.Millisecond, nil)
	cancel2()
	start := time.Now()
	if wait() {
		t.Fatal("stuck worker reported as finished")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("grace period not bounded")
	}
}
