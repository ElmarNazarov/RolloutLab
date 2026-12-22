package rehearsal

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/lab"
)

// labSetupSample is one lab setup of the RL-NFR-04 series. A failed setup keeps its row (error set)
// so it stays in the run count.
type labSetupSample struct {
	Run        int     `json:"run"`
	LabID      string  `json:"labId,omitempty"`
	SetupS     float64 `json:"setup_s"`
	InfraUpS   float64 `json:"infra_up_s"`
	TeardownS  float64 `json:"teardown_s"`
	Containers int     `json:"containers"`
	Error      string  `json:"error,omitempty"`
}

func secs(d time.Duration) float64 { return math.Round(d.Seconds()*1000) / 1000 }

// RL-NFR-04: reference small cached lab setup series. Each run is timed from the lab request
// (Env.open: lab Up, baseline schema, fixture, flags, old revision healthy) to lab.ready, the same
// span a campaign records per run, on the warehouse reference topology with cached images. Runs
// only when ROLLOUTLAB_NFR04_OUT names the result file (scripts/bench/reference-host.sh lab);
// ROLLOUTLAB_NFR04_RUNS sets the run count (default 20) and ROLLOUTLAB_LAB_CPUSET pins every lab
// container to the CPUs of the emulated reference host.
func TestReferenceLabSetupSeries(t *testing.T) {
	out := os.Getenv("ROLLOUTLAB_NFR04_OUT")
	if out == "" {
		t.Skip("set ROLLOUTLAB_NFR04_OUT and ROLLOUTLAB_TEST_DOCKER=1 to record the RL-NFR-04 lab setup series")
	}
	runs := 20
	if v := os.Getenv("ROLLOUTLAB_NFR04_RUNS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("ROLLOUTLAB_NFR04_RUNS=%q is not a positive integer", v)
		}
		runs = n
	}
	env := warehouseEnv(t, "release.yaml")
	cpuset := os.Getenv("ROLLOUTLAB_LAB_CPUSET")
	if cpuset != "" {
		rt, ok := env.Runtime.(*lab.DockerRuntime)
		if !ok {
			t.Fatalf("CPU pinning needs the Docker lab runtime, got %T", env.Runtime)
		}
		if err := rt.C.SetCPUSet(cpuset); err != nil {
			t.Fatal(err)
		}
	}
	var samples []labSetupSample
	failed := 0
	for i := 1; i <= runs; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		start := time.Now()
		s, err := env.open(ctx, labID(fmt.Sprintf("t-nfr04-%02d-", i)))
		smp := labSetupSample{Run: i, SetupS: secs(time.Since(start))}
		if err != nil {
			smp.Error = err.Error()
			failed++
		} else {
			smp.LabID, smp.Containers = s.l.ID, len(s.l.Instances)
			for _, ev := range s.trace.Events {
				if ev.Kind == "lab.up" {
					smp.InfraUpS = secs(time.Duration(ev.DurationMs) * time.Millisecond)
				}
			}
			down := time.Now()
			s.close(ctx)
			smp.TeardownS = secs(time.Since(down))
		}
		cancel()
		t.Logf("run %d: setup %.3fs infra %.3fs teardown %.3fs containers %d %s", i, smp.SetupS, smp.InfraUpS, smp.TeardownS, smp.Containers, smp.Error)
		samples = append(samples, smp)
	}
	doc := map[string]any{
		"benchmark":   "nfr04-lab-setup",
		"requirement": "RL-NFR-04",
		"topology":    map[string]string{"example": "examples/warehouse", "release": "release.yaml"},
		"span":        "Env.open request to lab.ready (lab Up, baseline, fixture, flags, old revision healthy); images cached",
		"runs":        runs,
		"labCpuset":   cpuset,
		"recordedAt":  time.Now().UTC().Format(time.RFC3339),
		"samples":     samples,
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if failed > 0 {
		t.Errorf("%d of %d lab setups failed (recorded in %s)", failed, runs, out)
	}
}
