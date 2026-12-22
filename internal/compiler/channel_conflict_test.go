package compiler

import (
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-10, RL-FR-07, RL-NFR-05: a channel declared with different shapes by two approved contracts
// of one service version reaches the model as an UNKNOWN fact on that version (never a pass), naming
// both contract ids, and the IR stays deterministic. Identical shapes add no unknown.
func TestChannelConflictBecomesModelUnknown(t *testing.T) {
	build := func(t *testing.T, writesB string) *IR {
		reg, err := releases.LoadDir("../../examples/warehouse")
		if err != nil {
			t.Fatal(err)
		}
		spec := reg.Releases["release.yaml"]
		approved := map[string]bool{}
		for _, id := range spec.Contracts {
			approved[id] = true
		}
		for id, w := range map[string]string{"catalog-cache-a": "Catalog.v1", "catalog-cache-b": writesB} {
			reg.Contracts[id] = releases.Contract{ID: id, ContractKind: "cache", Service: "api", ServiceVersion: "v2",
				Cache: &releases.ChannelContract{Channel: "catalog", Writes: w, Reads: []string{w}}}
			approved[id] = true
		}
		inv, err := inventory.Build(reg, spec, inventory.Options{ApprovedContracts: approved})
		if err != nil {
			t.Fatal(err)
		}
		ir, gaps, err := Build(spec, inv, policy.Builtin().Effective(policy.Budget{}))
		if err != nil {
			t.Fatal(err)
		}
		if len(gaps) != 0 {
			t.Fatalf("gaps %+v", gaps)
		}
		return ir
	}
	ir := build(t, "Catalog.v2")
	var hit []Unknown
	for _, u := range ir.Model.Unknowns {
		if u.Subject == "service:api@new" && strings.Contains(u.Reason, "catalog-cache-a") && strings.Contains(u.Reason, "catalog-cache-b") {
			hit = append(hit, u)
		}
	}
	if len(hit) != 1 {
		t.Fatalf("model unknowns %+v", ir.Model.Unknowns)
	}
	for i := 0; i < 50; i++ {
		if d := build(t, "Catalog.v2").Digest(); d != ir.Digest() {
			t.Fatalf("build %d: digest %s != %s", i, d, ir.Digest())
		}
	}
	if same := build(t, "Catalog.v1"); len(same.Model.Unknowns) != 0 {
		t.Fatalf("identical shapes produced unknowns %+v", same.Model.Unknowns)
	}
}
