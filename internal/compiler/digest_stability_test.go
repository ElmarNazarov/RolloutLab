package compiler

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// referenceExamples lists every example project with a release spec.
func referenceExamples(t *testing.T) []string {
	t.Helper()
	ms, err := filepath.Glob("../../examples/*/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range ms {
		out = append(out, filepath.Dir(m))
	}
	if len(out) < 5 {
		t.Fatalf("reference examples: %v", out)
	}
	return out
}

func digestOf(t *testing.T, reg *releases.Registry, approved map[string]bool) string {
	t.Helper()
	spec := reg.Releases["release.yaml"]
	inv, err := inventory.Build(reg, spec, inventory.Options{ApprovedContracts: approved})
	if err != nil {
		t.Fatal(err)
	}
	b := policy.Builtin().Effective(policy.Budget{MaxPlans: spec.Budget.MaxPlans, MaxStates: spec.Budget.MaxStates})
	ir, _, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	return ir.Digest()
}

// syntheticContracts draws 2..5 approved db, cache and event contracts on the example's services,
// several of them on one service version and some on one channel: the shapes whose IR order used to
// follow Go's randomised map iteration (RolloutBench unsafe-db-contract-requires-dropped/memcached-py).
func syntheticContracts(rng *rand.Rand, services []string) []releases.Contract {
	var out []releases.Contract
	for i, n := 0, 2+rng.Intn(4); i < n; i++ {
		c := releases.Contract{ID: fmt.Sprintf("prop-%02d-%d", rng.Intn(100), i), Service: services[rng.Intn(len(services))],
			ServiceVersion: []string{"v1", "v2"}[rng.Intn(2)]}
		ch := &releases.ChannelContract{Channel: []string{"catalog", "orders.created"}[rng.Intn(2)],
			Writes: fmt.Sprintf("Shape.v%d", 1+rng.Intn(2))}
		ch.Reads = []string{ch.Writes}
		switch rng.Intn(3) {
		case 0:
			c.ContractKind, c.DB = "db", &releases.DBContract{Requires: []string{"col:orders.id"}}
		case 1:
			c.ContractKind, c.Cache = "cache", ch
		default:
			c.ContractKind, c.Event = "event", ch
		}
		out = append(out, c)
	}
	return out
}

// RL-NFR-05, RL-FR-07 (property): for every reference example the IR digest is a function of the
// inputs only. With the release's approved contracts and with seeded random sets of extra approved
// contracts, every build (Go randomises map iteration on every range) and every reload of the inputs
// yields the same digest.
func TestReferenceExamplesIRDigestStable(t *testing.T) {
	for ei, dir := range referenceExamples(t) {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			t.Parallel()
			load := func() *releases.Registry {
				reg, err := releases.LoadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				return reg
			}
			reg := load()
			spec := reg.Releases["release.yaml"]
			approved := map[string]bool{}
			for _, id := range spec.Contracts {
				approved[id] = true
			}
			want := digestOf(t, reg, approved)
			for i := 0; i < 50; i++ {
				r := reg
				if i%25 == 0 {
					r = load()
				}
				if got := digestOf(t, r, approved); got != want {
					t.Fatalf("release contracts, build %d: IR digest %s != %s", i, got, want)
				}
			}
			inv, err := inventory.Build(reg, spec, inventory.Options{ApprovedContracts: approved})
			if err != nil {
				t.Fatal(err)
			}
			var services []string
			for _, s := range inv.Services {
				services = append(services, s.Name)
			}
			rng := rand.New(rand.NewSource(int64(20261222 + ei)))
			for cfg := 0; cfg < 6; cfg++ {
				extra := syntheticContracts(rng, services)
				r, ok := load(), map[string]bool{}
				for id := range approved {
					ok[id] = true
				}
				for _, c := range extra {
					r.Contracts[c.ID] = c
					ok[c.ID] = true
				}
				want := digestOf(t, r, ok)
				for i := 0; i < 20; i++ {
					if got := digestOf(t, r, ok); got != want {
						t.Fatalf("extra contracts %+v, build %d: IR digest %s != %s", extra, i, got, want)
					}
				}
			}
		})
	}
}
