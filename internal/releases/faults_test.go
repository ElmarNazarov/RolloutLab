package releases

import (
	"os"
	"testing"

	"github.com/rolloutlab/rolloutlab/schemas"
)

// RL-FR-19: the workload schema declares network latency (delay with latencyMs and optional
// jitterMs), the former pause as stall, and worker interruption; a delay without latency or with an
// out-of-range latency is refused.
func TestWorkloadFaultSchema(t *testing.T) {
	base, err := os.ReadFile("../../examples/warehouse/workloads/warehouse-flow-v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	doc := func(fault string) []byte { return []byte(string(base) + "faults:\n  - " + fault + "\n") }
	var w Workload
	if err := Decode(doc("{id: slow, kind: delay, target: postgres, atStep: 2, durationMs: 2000, latencyMs: 250, jitterMs: 50}"), schemas.Workload, &w); err != nil {
		t.Fatal(err)
	}
	if f := w.Faults[0]; f.LatencyMs != 250 || f.JitterMs != 50 || f.DurationMs != 2000 {
		t.Fatalf("fault %+v", f)
	}
	for _, ok := range []string{
		"{id: s, kind: delay, target: api, latencyMs: 1}",
		"{id: s, kind: stall, target: api, atStep: 1, durationMs: 500}",
		"{id: s, kind: workerInterrupt, target: api, atStep: 2}",
		"{id: s, kind: timeout, target: redis, atStep: 1}",
	} {
		if err := Decode(doc(ok), schemas.Workload, &w); err != nil {
			t.Fatalf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"{id: s, kind: delay, target: api}",
		"{id: s, kind: delay, target: api, latencyMs: 0}",
		"{id: s, kind: delay, target: api, latencyMs: 60001}",
		"{id: s, kind: delay, target: api, latencyMs: 10, jitterMs: -1}",
		"{id: s, kind: delay, target: api, latencyMs: 10, jitterMs: 60001}",
		"{id: s, kind: netem, target: api}",
	} {
		if err := Decode(doc(bad), schemas.Workload, &w); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}
