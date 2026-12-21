package oracle

import (
	"reflect"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-16: on partitioned brokers queueLag carries the per-partition pending events as evidence
// and names the lagging partitions; an unreadable depth stays INCONCLUSIVE.
func TestQueueLagReportsPartitions(t *testing.T) {
	inv := releases.Invariant{ID: "lag", Expect: map[string]map[string]any{"queueLag": {"max": float64(0)}}}
	r := Evaluate(nil, inv, Observations{Pending: map[string]int{"orders": 3, "reporting": 0}, Partitions: map[string][]int{"orders": {0, 3, 0}, "reporting": {0}}})
	if r.Status != Fail || !strings.Contains(r.Detail, "orders=3 [p1=3]") {
		t.Fatalf("result %+v", r)
	}
	if got, _ := r.Observed["partitions"].(map[string][]int); !reflect.DeepEqual(got["orders"], []int{0, 3, 0}) {
		t.Fatalf("observed %+v", r.Observed)
	}
	r = Evaluate(nil, inv, Observations{Pending: map[string]int{"orders": -1}, Partitions: map[string][]int{}})
	if r.Status != Inconclusive {
		t.Fatalf("unreadable depth %+v", r)
	}
	r = Evaluate(nil, inv, Observations{Pending: map[string]int{"orders": 0}})
	if r.Status != Pass || r.Observed["partitions"] != nil {
		t.Fatalf("drained without partitions %+v", r)
	}
}
