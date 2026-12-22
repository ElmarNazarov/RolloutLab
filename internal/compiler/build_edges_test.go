package compiler

import (
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-07: Build normalizes what the planner cannot represent: an unknown service kind is
// modeled as http, maxUnavailable is clamped to the replica count, version labels v1/v2 map to
// old/new, and flags carry their version requirements.
func TestBuildNormalizesServicesAndFlags(t *testing.T) {
	spec, inv, b := synthetic()
	inv.Services[0].Kind = "cronjob"
	inv.Services[0].MaxUnavailable = 9
	inv.Usage = []inventory.VersionUsage{{Service: "api", Version: "new", Channels: []inventory.ChannelUse{
		{Channel: "orders", Kind: "queue", Writes: "orders.v2", Reads: []string{"orders.v1", "orders.v2"}},
		{Channel: "cache", Kind: "cache"},
	}}}
	inv.Channels = []inventory.ChannelUse{{Channel: "orders", Kind: "queue"}}
	spec.Flags = []releases.FlagSpec{{Name: "ship", Target: true, Requires: []string{"col:t.new"}, RequiresVersions: []string{"api@v2", "api@v1", "api@canary"}}}
	ir, _, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	svc := ir.Model.Services[0]
	if svc.Kind != "http" || svc.MaxUnavailable != 2 {
		t.Fatalf("service %+v", svc)
	}
	nv := svc.Versions[NewLabel]
	if nv.Writes["orders"] != "orders.v2" || len(nv.Reads["orders"]) != 2 || nv.Writes["cache"] != "" || nv.Reads["cache"] != nil {
		t.Fatalf("new version channels %+v", nv)
	}
	if ov := svc.Versions[OldLabel]; len(ov.Writes) != 0 || ov.Requires == nil {
		t.Fatalf("old version without usage must be empty, not nil: %+v", ov)
	}
	f := ir.Model.Flags[0]
	want := []VersionRef{{"api", NewLabel}, {"api", OldLabel}, {"api", "canary"}}
	if len(f.RequiresVersions) != 3 || f.RequiresVersions[0] != want[0] || f.RequiresVersions[1] != want[1] || f.RequiresVersions[2] != want[2] || !f.Target {
		t.Fatalf("flag %+v", f)
	}
	if len(ir.Model.Channels) != 1 || ir.Model.Channels[0].Initial == nil {
		t.Fatalf("channels %+v", ir.Model.Channels)
	}
}

// RL-FR-07, RL-FR-10: migration, channel and flag unknowns are model facts; unknowns about anything
// else are coverage gaps, never dropped.
func TestBuildRoutesUnknowns(t *testing.T) {
	spec, inv, b := synthetic()
	inv.Unknowns = []inventory.Unknown{
		{Subject: "migration:expand_new", Reason: "opaque"},
		{Subject: "channel:orders", Reason: "no contract"},
		{Subject: "flag:ship", Reason: "dynamic"},
		{Subject: "route:/v1/orders", Reason: "dynamic path"},
	}
	ir, gaps, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	var subjects []string
	for _, u := range ir.Model.Unknowns {
		subjects = append(subjects, u.Subject)
	}
	if strings.Join(subjects, ",") != "channel:orders,flag:ship,migration:expand_new" {
		t.Fatalf("model unknowns %v", subjects)
	}
	if len(gaps) != 1 || gaps[0].Subject != "route:/v1/orders" {
		t.Fatalf("gaps %+v", gaps)
	}
}

// RL-FR-07: a release with no modelable service is INVALID_INPUT, and its gaps are still returned.
func TestBuildWithoutServicesIsInvalid(t *testing.T) {
	spec, inv, b := synthetic()
	inv.Services = nil
	inv.Unknowns = []inventory.Unknown{{Subject: "service:ghost", Reason: "not in scope"}}
	ir, gaps, err := Build(spec, inv, b)
	if ir != nil || domain.CodeOf(err) != domain.CodeInvalidInput || len(gaps) != 1 {
		t.Fatalf("%v %+v %v", ir, gaps, err)
	}
}

// RL-FR-15: a service whose name cannot fit a model channel is a gRPC coverage gap, not modelled.
func TestGRPCLongServiceNameIsAGap(t *testing.T) {
	spec, inv, b := synthetic()
	long := strings.Repeat("s", 124)
	inv.Services[0].Name = long
	inv.RPC = []inventory.RPCCompat{{Service: long, Approved: true, Verdict: grpcwire.Breaking, OldContract: "a", NewContract: "b"}}
	ir, gaps, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(ir.Model.Channels) != 0 || len(gaps) != 1 || !strings.Contains(gaps[0].Reason, "too long") {
		t.Fatalf("channels %+v gaps %+v", ir.Model.Channels, gaps)
	}
}

// RL-FR-07, RL-FR-26: the irreversibility table. Removals are always barriers; an approved
// rollback makes an additive change reversible; a backfill is a barrier only when it overwrites a
// column of the initial schema; an opaque adapter is a barrier unless it declares its additions.
func TestIrreversibleTable(t *testing.T) {
	initial := map[string]bool{"col:orders.status": true}
	for _, tc := range []struct {
		name string
		m    inventory.MigrationEffect
		want bool
	}{
		{"removal with rollback", inventory.MigrationEffect{Kind: "sql", Removes: []string{"col:orders.old"}, Reversible: true}, true},
		{"additive sql", inventory.MigrationEffect{Kind: "sql", Adds: []string{"col:orders.new"}}, false},
		{"backfill into new column", inventory.MigrationEffect{Kind: "backfill", Adds: []string{"backfilled:orders.new"}}, false},
		{"backfill over initial column", inventory.MigrationEffect{Kind: "backfill", Adds: []string{"backfilled:orders.status"}}, true},
		{"approved rollback of a backfill", inventory.MigrationEffect{Kind: "backfill", Adds: []string{"backfilled:orders.status"}, Reversible: true}, false},
		{"opaque adapter", inventory.MigrationEffect{Kind: "command"}, true},
		{"opaque adapter declaring additions", inventory.MigrationEffect{Kind: "command", Adds: []string{"table:audit"}}, false},
		{"opaque adapter with rollback", inventory.MigrationEffect{Kind: "command", Reversible: true}, false},
	} {
		if got := irreversible(tc.m, initial); got != tc.want {
			t.Errorf("%s: irreversible=%v, want %v", tc.name, got, tc.want)
		}
	}
}

// RL-FR-07: digests are stable for equal IRs and differ when the model changes.
func TestDigestTracksModel(t *testing.T) {
	a, b := minimalIR(t), minimalIR(t)
	if a.Digest() != b.Digest() || !strings.HasPrefix(a.Digest(), "sha256:") {
		t.Fatalf("%s %s", a.Digest(), b.Digest())
	}
	b.Model.Services[0].Replicas++
	if a.Digest() == b.Digest() {
		t.Fatal("digest ignores the model")
	}
}
