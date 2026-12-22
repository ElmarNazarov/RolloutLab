package compiler

import (
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
)

// RL-FR-07, RL-FR-26, SD-01: every clause of the Master 8.4 irreversibility rule, one case each
// (docs/rfcs/0005-sd01-irreversibility-and-enumeration-incomplete.md).
func TestIrreversibilityRuleClauses(t *testing.T) {
	initial := map[string]bool{"col:orders.status": true}
	cases := []struct {
		name string
		m    inventory.MigrationEffect
		want bool
	}{
		{"(1) removal is a barrier", inventory.MigrationEffect{Kind: "sql", Removes: []string{"col:orders.legacy"}}, true},
		{"(1) removal stays a barrier with an approved rollback", inventory.MigrationEffect{Kind: "sql", Removes: []string{"col:orders.legacy"}, Reversible: true}, true},
		{"(2) backfill into a pre-existing column without rollback", inventory.MigrationEffect{Kind: "backfill", Adds: []string{"backfilled:orders.status"}}, true},
		{"(2) backfill into a pre-existing column with an approved rollback", inventory.MigrationEffect{Kind: "backfill", Adds: []string{"backfilled:orders.status"}, Reversible: true}, false},
		{"backfill into a column created by the release", inventory.MigrationEffect{Kind: "backfill", Adds: []string{"backfilled:orders.shipping"}}, false},
		{"(3) opaque adapter without effects and without rollback", inventory.MigrationEffect{Kind: "plugin:atlas"}, true},
		{"(3) opaque adapter without effects but with an approved rollback", inventory.MigrationEffect{Kind: "plugin:atlas", Reversible: true}, false},
		{"opaque adapter that declares adds only", inventory.MigrationEffect{Kind: "plugin:atlas", Adds: []string{"col:orders.shipping"}}, false},
		{"additive sql", inventory.MigrationEffect{Kind: "sql", Adds: []string{"col:orders.shipping"}}, false},
		{"sql with no analysable effect is not opaque", inventory.MigrationEffect{Kind: "sql"}, false},
	}
	for _, c := range cases {
		if got := irreversible(c.m, initial); got != c.want {
			t.Errorf("%s: irreversible=%v, want %v", c.name, got, c.want)
		}
	}
}
