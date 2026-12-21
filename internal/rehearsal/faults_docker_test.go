package rehearsal

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/oracle"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-19, RL-FR-20: a workerInterrupt in a warehouse run kills one API replica (SIGKILL) while the
// step's traffic window runs. With two replicas the remaining one serves the rest of the window and
// the killed one is restarted after it; with a single replica the lab restarts it at once and
// records the recovery time. In both cases the run observes the loss and the recovery, the fault is
// never UNSUPPORTED, and the ack ledger check finds no acknowledged write lost.
func TestDockerWorkerInterrupt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		replicas int
		actions  []string
		recovery string
		loss     string
	}{
		// The rolling plan has one deploy step per old replica.
		{"several", 2, best, "rerouted to 1 remaining replica", "replicas 2 -> 1"},
		{"single", 1, []string{"migrate:expand_orders", "deploy:api", "migrate:populate_shipping_status", "migrate:remove_old_status"}, "single replica", "replicas 1 -> 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := warehouseEnv(t, "release.yaml")
			env.Inventory.Services[0].OldReplicas = tc.replicas
			env.Workload.Schedule.PerStep = 24
			env.Workload.Faults = []releases.FaultSpec{{ID: "kill-api", Kind: "workerInterrupt", Target: "api", AtStep: 1}}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			tr := env.Run(ctx, tc.actions, RunOptions{LabID: labID("t-wi-" + tc.name + "-")})
			if tr.InfraError != "" || tr.Failure != "" {
				t.Fatalf("infra %q failure %q", tr.InfraError, tr.Failure)
			}
			for _, u := range tr.Unsupported {
				if strings.Contains(u, "kill-api") {
					t.Fatalf("interrupt not injected: %s", u)
				}
			}
			var injected, recovered string
			for _, e := range tr.Events {
				switch {
				case e.Kind == "fault.injected" && e.Action == "workerInterrupt":
					injected = e.Detail
				case e.Kind == "fault.recovered" && e.Action == "workerInterrupt":
					recovered = e.Detail
				}
			}
			if !strings.Contains(injected, "SIGKILL") || !strings.Contains(injected, tc.loss) {
				t.Fatalf("loss not observed: %q", injected)
			}
			if !strings.Contains(recovered, tc.recovery) || !strings.Contains(recovered, "requests failed after the kill") {
				t.Fatalf("recovery not recorded: %q", recovered)
			}
			passed := false
			for _, c := range tr.Checkpoints {
				for _, r := range c.Results {
					if r.Invariant != "acknowledged-writes-preserved-v1" {
						continue
					}
					if r.Status == oracle.Fail {
						t.Fatalf("acknowledged writes lost after %d steps: %s", c.AfterSteps, r.Detail)
					}
					if r.Status == oracle.Pass {
						passed = true
					}
				}
			}
			if !passed {
				t.Fatal("the ack ledger was never verified")
			}
			if got := len(tr.Checkpoints); got != len(tc.actions)+1 {
				t.Fatalf("checkpoints %d", got)
			}
			t.Logf("%s: %s; %s; status %s", tc.name, injected, recovered, tr.Status())
		})
	}
}
