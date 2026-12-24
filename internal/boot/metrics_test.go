package boot

import (
	"context"
	"strings"
	"testing"
)

// RL-NFR-08: the backlog limit comes from ROLLOUTLAB_MAX_QUEUED_PER_PROJECT; a bad value is refused.
func TestMaxQueuedPerProjectFromEnv(t *testing.T) {
	t.Setenv("ROLLOUTLAB_MAX_QUEUED_PER_PROJECT", "7")
	var c Config
	c.FromEnv()
	if c.Err() != nil || c.MaxQueuedPerProject != 7 {
		t.Fatalf("got %d err %v", c.MaxQueuedPerProject, c.Err())
	}
	for _, bad := range []string{"0", "-1", "x", "100000"} {
		t.Setenv("ROLLOUTLAB_MAX_QUEUED_PER_PROJECT", bad)
		c = Config{}
		c.FromEnv()
		if c.Err() == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// RL-NFR-08 load shedding: the API in-flight bound and the global campaign backlog limit come from
// the server environment; a value that is not a number in range is a configuration error.
func TestLoadSheddingLimitsFromEnv(t *testing.T) {
	t.Setenv("ROLLOUTLAB_MAX_INFLIGHT_REQUESTS", "50")
	t.Setenv("ROLLOUTLAB_MAX_QUEUED_GLOBAL", "40")
	t.Setenv("ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS", "300")
	var c Config
	c.FromEnv()
	if c.Err() != nil || c.MaxInFlightRequests != 50 || c.MaxQueuedGlobal != 40 || c.RequestBodyTimeoutSeconds != 300 {
		t.Fatalf("got in-flight %d global %d body timeout %d err %v", c.MaxInFlightRequests, c.MaxQueuedGlobal, c.RequestBodyTimeoutSeconds, c.Err())
	}
	for _, name := range []string{"ROLLOUTLAB_MAX_INFLIGHT_REQUESTS", "ROLLOUTLAB_MAX_QUEUED_GLOBAL", "ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS"} {
		for _, bad := range []string{"0", "-1", "x", "100000000"} {
			t.Setenv(name, bad)
			c = Config{}
			c.FromEnv()
			if c.Err() == nil {
				t.Errorf("%s=%q accepted", name, bad)
			}
		}
		t.Setenv(name, "")
	}
	t.Setenv("ROLLOUTLAB_MAX_QUEUED_GLOBAL", "11")
	p, err := Open(context.Background(), Config{DataDir: t.TempDir(), NoLab: true, PlannerPath: "/nonexistent"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Engine.MaxQueuedGlobal != 11 || p.Engine.GlobalQueueLimit() != 11 {
		t.Fatalf("engine global limit %d", p.Engine.MaxQueuedGlobal)
	}
}

// §13: an opened plane has a registry with the queue limit and the queue gauges wired to the engine.
func TestOpenWiresMetrics(t *testing.T) {
	t.Setenv("ROLLOUTLAB_MAX_QUEUED_PER_PROJECT", "9")
	p, err := Open(context.Background(), Config{DataDir: t.TempDir(), NoLab: true, PlannerPath: "/nonexistent"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Engine.Metrics == nil || p.Metrics == nil {
		t.Fatal("metrics not wired")
	}
	var b strings.Builder
	if err := p.Metrics.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rolloutlab_admission_queue_limit 9\n", "# TYPE rolloutlab_queue_depth gauge\n", "rolloutlab_build_info{version="} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
}
