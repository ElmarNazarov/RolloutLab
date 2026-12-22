package cli

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/metrics"
)

// RL-NFR-08, §13: --metrics-listen serves the plane's registry at /metrics; empty serves nothing.
func TestStartMetricsServesRegistry(t *testing.T) {
	reg := metrics.NewRegistry()
	reg.Counter("rolloutlab_test_total", "t").Inc()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	stop, bound, err := startMetrics(context.Background(), nil, reg, "127.0.0.1:0", log)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if len(bound) != 1 {
		t.Fatalf("bound %v", bound)
	}
	resp, err := http.Get("http://" + bound[0] + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "rolloutlab_test_total 1") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	resp, err = http.Get("http://" + bound[0] + "/v1/projects")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("the metrics listener must serve nothing but /metrics, got %d", resp.StatusCode)
	}
	stop2, bound2, err := startMetrics(context.Background(), nil, reg, "", log)
	if err != nil || bound2 != nil {
		t.Fatalf("empty addr: %v %v", bound2, err)
	}
	stop2()
}
