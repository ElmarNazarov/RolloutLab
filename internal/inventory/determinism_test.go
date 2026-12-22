package inventory

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// withContracts loads examples/warehouse and adds approved contracts for the api service: several
// for the same service version, as the RolloutBench memcached base plus a DB contract has.
func withContracts(t *testing.T, cs ...releases.Contract) (*releases.Registry, releases.ReleaseSpec, map[string]bool) {
	t.Helper()
	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	approved := map[string]bool{}
	for _, id := range spec.Contracts {
		approved[id] = true
	}
	for _, c := range cs {
		reg.Contracts[c.ID] = c
		approved[c.ID] = true
	}
	return reg, spec, approved
}

func inventoryJSON(t *testing.T, reg *releases.Registry, spec releases.ReleaseSpec, approved map[string]bool) string {
	t.Helper()
	inv, err := Build(reg, spec, Options{ApprovedContracts: approved})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// RL-NFR-05, RL-FR-07: the inventory of identical inputs is identical. Approved contracts live in a
// map; walking it in Go's randomised order put the per-version provenance of two contracts on the
// same service version (a cache contract and a DB contract, the RolloutBench case
// unsafe-db-contract-requires-dropped/memcached-py) in a random order, which changed the IR digest
// between the campaign and its replay.
func TestBuildApprovedContractsDeterministic(t *testing.T) {
	reg, spec, approved := withContracts(t,
		releases.Contract{ID: "orders-db-v2", ContractKind: "db", Service: "api", ServiceVersion: "v2",
			DB: &releases.DBContract{Requires: []string{"col:orders.created_at"}}},
		releases.Contract{ID: "catalog-cache-v2", ContractKind: "cache", Service: "api", ServiceVersion: "v2",
			Cache: &releases.ChannelContract{Channel: "catalog", Writes: "Catalog.v1", Reads: []string{"Catalog.v1"}}},
		releases.Contract{ID: "orders-events-v2", ContractKind: "event", Service: "api", ServiceVersion: "v2",
			Event: &releases.ChannelContract{Channel: "orders.created", Writes: "OrderCreated.v2", Reads: []string{"OrderCreated.v2"}}},
	)
	want := inventoryJSON(t, reg, spec, approved)
	for i := 0; i < 200; i++ {
		if got := inventoryJSON(t, reg, spec, approved); got != want {
			t.Fatalf("build %d differs from build 0:\n%s\n%s", i, got, want)
		}
	}
	inv, _ := Build(reg, spec, Options{ApprovedContracts: approved})
	var refs []string
	for _, u := range inv.Usage {
		if u.Service == "api" && u.Version == "new" {
			for _, p := range u.Provenance {
				if p.Kind == "declared" {
					refs = append(refs, p.Reference)
				}
			}
		}
	}
	// Contracts are visited in id order: the provenance order is part of the canonical IR.
	wantRefs := []string{"contract:catalog-cache-v2", "contract:orders-db-v2", "contract:orders-events-v2"}
	if len(refs) != len(wantRefs) {
		t.Fatalf("declared provenance %v, want %v", refs, wantRefs)
	}
	for i := range refs {
		if refs[i] != wantRefs[i] {
			t.Fatalf("declared provenance %v, want %v", refs, wantRefs)
		}
	}
}

// RL-NFR-05, RL-FR-07: two approved contracts of one service version that declare the same channel
// produce the same inventory every time (the channel list is ordered by channel, then contract id),
// so the model's writes/reads for that channel cannot flip between builds and change a verdict.
func TestBuildSameChannelTwoContractsDeterministic(t *testing.T) {
	reg, spec, approved := withContracts(t,
		releases.Contract{ID: "catalog-cache-a", ContractKind: "cache", Service: "api", ServiceVersion: "v2",
			Cache: &releases.ChannelContract{Channel: "catalog", Writes: "Catalog.v1", Reads: []string{"Catalog.v1"}}},
		releases.Contract{ID: "catalog-cache-b", ContractKind: "cache", Service: "api", ServiceVersion: "v2",
			Cache: &releases.ChannelContract{Channel: "catalog", Writes: "Catalog.v2", Reads: []string{"Catalog.v2"}}},
	)
	want := inventoryJSON(t, reg, spec, approved)
	for i := 0; i < 200; i++ {
		if got := inventoryJSON(t, reg, spec, approved); got != want {
			t.Fatalf("build %d differs from build 0:\n%s\n%s", i, got, want)
		}
	}
}

func cacheContract(id, version, writes string, reads ...string) releases.Contract {
	return releases.Contract{ID: id, ContractKind: "cache", Service: "api", ServiceVersion: version,
		Cache: &releases.ChannelContract{Channel: "catalog", Writes: writes, Reads: reads}}
}

func channelConflicts(inv *Inventory) []Unknown {
	var out []Unknown
	for _, u := range inv.Unknowns {
		if strings.Contains(u.Reason, "declare channel") {
			out = append(out, u)
		}
	}
	return out
}

// RL-FR-10, RL-FR-05, RL-NFR-05: two approved contracts of one service version that declare one
// channel with different write or read shapes are a conflict, never a silent pick: the service
// version gets an UNKNOWN naming both contract ids (shown by release inspect as an inventory gap,
// modelled as an unknown fact so no plan running that version can be MODEL_PASS).
func TestBuildChannelConflictIsUnknown(t *testing.T) {
	for name, cs := range map[string][]releases.Contract{
		"writes": {cacheContract("catalog-cache-a", "v2", "Catalog.v1", "Catalog.v1"), cacheContract("catalog-cache-b", "v2", "Catalog.v2", "Catalog.v1")},
		"reads":  {cacheContract("catalog-cache-a", "v2", "Catalog.v1", "Catalog.v1"), cacheContract("catalog-cache-b", "v2", "Catalog.v1", "Catalog.v1", "Catalog.v2")},
		"kind": {cacheContract("catalog-cache-a", "v2", "Catalog.v1", "Catalog.v1"), {ID: "catalog-cache-b", ContractKind: "event", Service: "api", ServiceVersion: "v2",
			Event: &releases.ChannelContract{Channel: "catalog", Writes: "Catalog.v1", Reads: []string{"Catalog.v1"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			reg, spec, approved := withContracts(t, cs...)
			inv, err := Build(reg, spec, Options{ApprovedContracts: approved})
			if err != nil {
				t.Fatal(err)
			}
			got := channelConflicts(inv)
			if len(got) != 1 || got[0].Subject != "service:api@new" ||
				!strings.Contains(got[0].Reason, "catalog-cache-a") || !strings.Contains(got[0].Reason, "catalog-cache-b") ||
				!strings.Contains(got[0].Reason, "catalog") {
				t.Fatalf("conflict unknowns %+v (all %+v)", got, inv.Unknowns)
			}
		})
	}
}

// RL-FR-10: identical shapes from two approved contracts, the same shape on different versions, and
// an unapproved conflicting contract are not conflicts.
func TestBuildChannelNoConflict(t *testing.T) {
	for name, tc := range map[string]struct {
		cs         []releases.Contract
		unapproved string
	}{
		"identical":      {cs: []releases.Contract{cacheContract("catalog-cache-a", "v2", "Catalog.v1", "Catalog.v1"), cacheContract("catalog-cache-b", "v2", "Catalog.v1", "Catalog.v1")}},
		"reads-reorder":  {cs: []releases.Contract{cacheContract("catalog-cache-a", "v2", "Catalog.v2", "Catalog.v1", "Catalog.v2"), cacheContract("catalog-cache-b", "v2", "Catalog.v2", "Catalog.v2", "Catalog.v1")}},
		"other-versions": {cs: []releases.Contract{cacheContract("catalog-cache-v1", "v1", "Catalog.v1", "Catalog.v1"), cacheContract("catalog-cache-v2", "v2", "Catalog.v2", "Catalog.v2")}},
		"unapproved":     {cs: []releases.Contract{cacheContract("catalog-cache-a", "v2", "Catalog.v1", "Catalog.v1"), cacheContract("catalog-cache-b", "v2", "Catalog.v2", "Catalog.v2")}, unapproved: "catalog-cache-b"},
	} {
		t.Run(name, func(t *testing.T) {
			reg, spec, approved := withContracts(t, tc.cs...)
			delete(approved, tc.unapproved)
			inv, err := Build(reg, spec, Options{ApprovedContracts: approved})
			if err != nil {
				t.Fatal(err)
			}
			if got := channelConflicts(inv); len(got) != 0 {
				t.Fatalf("unexpected conflict: %+v", got)
			}
		})
	}
}
