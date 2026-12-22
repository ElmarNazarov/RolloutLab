package campaign

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

func cacheContractYAML(id, writes string) string {
	return "apiVersion: rolloutlab.io/v1\nkind: Contract\nid: " + id + "\ncontractKind: cache\nowner: team-orders\nversion: \"2\"\nservice: api\nserviceVersion: v2\n" +
		"cache:\n  channel: catalog\n  keyPattern: \"catalog:{sku}\"\n  writes: " + writes + "\n  reads: [" + writes + "]\n" +
		"provenance: {kind: declared, reference: internal/campaign/channel_conflict_test.go}\n"
}

// RL-FR-10, RL-NFR-06, RL-NFR-05: with two approved contracts of api v2 declaring the catalog cache
// channel with different shapes, the order that is safe for the unmodified warehouse is not
// MODEL_PASS (UNKNOWN on api@new) and the campaign verdict is not TESTED_PASS even when the lab
// "passes" it. With identical shapes the same order is MODEL_PASS (the conflict is what blocks it).
func TestChannelConflictNeverPasses(t *testing.T) {
	p := negPlanner(t)
	for _, tc := range []struct {
		name, writesB string
		conflict      bool
	}{{"conflicting", "Catalog.v2", true}, {"identical", "Catalog.v1", false}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := negFixture(t, "", negRelease(negMigrations, "", orderPlanned))
			for id, w := range map[string]string{"catalog-cache-a": "Catalog.v1", "catalog-cache-b": tc.writesB} {
				if err := os.WriteFile(filepath.Join(dir, "contracts", id+".yaml"), []byte(cacheContractYAML(id, w)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			plan, gaps, err := negPlan(t, p, dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Supplied) != 1 {
				t.Fatalf("supplied %+v errors %v", plan.Supplied, plan.ValidationErrors)
			}
			s := plan.Supplied[0]
			if !tc.conflict {
				if s.Verdict != "MODEL_PASS" {
					t.Fatalf("identical shapes: supplied %s (%s)", s.Verdict, s.Detail)
				}
				return
			}
			if s.Verdict == "MODEL_PASS" {
				t.Fatalf("conflicting channel contracts: supplied order MODEL_PASS: %s", s.Detail)
			}
			r := modelNegRun(t, plan, gaps)
			r.decide(true, false)
			if r.res.Verdict == domain.VerdictTestedPass || r.res.Gate.Passed || r.res.SelectedCandidate != nil {
				t.Fatalf("conflicting channel contracts became %s gate %+v", r.res.Verdict, r.res.Gate)
			}
			t.Logf("supplied=%s plan=%s campaign=%s gate=%s", s.Verdict, plan.Verdict, r.res.Verdict, r.res.Gate.Outcome)
		})
	}
}
