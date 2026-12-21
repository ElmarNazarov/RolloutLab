package compiler

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
)

func withRPC(verdict grpcwire.Severity, approved bool) (*IR, []ModelGap, error) {
	spec, inv, b := synthetic()
	f := grpcwire.Finding{Rule: grpcwire.RuleFieldType, Severity: verdict, Subject: "shop.v1.Order.qty", Detail: "x"}
	inv.RPC = []inventory.RPCCompat{{Service: "api", OldContract: "g1", NewContract: "g2", Approved: approved, Verdict: verdict, Findings: []grpcwire.Finding{f}}}
	return Build(spec, inv, b)
}

// RL-FR-15/RL-FR-07: approved gRPC wire compatibility enters the model.
func TestGRPCCompatibilityModelled(t *testing.T) {
	ir, gaps, err := withRPC(grpcwire.Breaking, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(gaps) != 0 {
		t.Fatalf("gaps: %+v", gaps)
	}
	var ch *Channel
	for i := range ir.Model.Channels {
		if ir.Model.Channels[i].Name == "grpc.api" {
			ch = &ir.Model.Channels[i]
		}
	}
	if ch == nil || ch.Kind != "queue" || !slices.Equal(ch.Initial, []string{"grpc.api.old"}) {
		t.Fatalf("channels: %+v", ir.Model.Channels)
	}
	v := ir.Model.Services[0].Versions
	if v[OldLabel].Writes["grpc.api"] != "grpc.api.old" || !slices.Equal(v[OldLabel].Reads["grpc.api"], []string{"grpc.api.old"}) ||
		v[NewLabel].Writes["grpc.api"] != "grpc.api.new" || !slices.Equal(v[NewLabel].Reads["grpc.api"], []string{"grpc.api.new"}) {
		t.Fatalf("versions: %+v", v)
	}
	if !slices.ContainsFunc(v[NewLabel].Provenance, func(p Provenance) bool { return p.Reference == "contract:g2" }) {
		t.Fatalf("provenance: %+v", v[NewLabel].Provenance)
	}

	ir, _, err = withRPC(grpcwire.Lossy, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(ir.Model.Channels) != 0 || !slices.ContainsFunc(ir.Model.Unknowns, func(u Unknown) bool {
		return u.Subject == "service:api@new" && strings.Contains(u.Reason, "FIELD_TYPE_CHANGED shop.v1.Order.qty")
	}) {
		t.Fatalf("lossy change must be an unknown fact: %+v %+v", ir.Model.Channels, ir.Model.Unknowns)
	}

	for _, sev := range []grpcwire.Severity{grpcwire.Compatible, grpcwire.MixedWindow} {
		ir, gaps, err = withRPC(sev, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(ir.Model.Channels) != 0 || len(ir.Model.Unknowns) != 0 || len(gaps) != 0 {
			t.Fatalf("%s: channels %+v unknowns %+v gaps %+v", sev, ir.Model.Channels, ir.Model.Unknowns, gaps)
		}
	}
}

func TestGRPCUnapprovedOrUnmodelledIsAGap(t *testing.T) {
	ir, gaps, err := withRPC(grpcwire.Breaking, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(ir.Model.Channels) != 0 || len(gaps) != 1 || gaps[0].Subject != "grpc:api" || !strings.Contains(gaps[0].Reason, "not approved") {
		t.Fatalf("channels %+v gaps %+v", ir.Model.Channels, gaps)
	}
	spec, inv, b := synthetic()
	inv.RPC = []inventory.RPCCompat{{Service: "ghost", Approved: true, Verdict: grpcwire.Breaking}}
	if _, gaps, err = Build(spec, inv, b); err != nil || len(gaps) != 1 || gaps[0].Subject != "grpc:ghost" {
		t.Fatalf("gaps %+v err %v", gaps, err)
	}
	spec, inv, b = synthetic()
	inv.Services[0].NewImage = inv.Services[0].OldImage
	inv.RPC = []inventory.RPCCompat{{Service: "api", Approved: true, Verdict: grpcwire.Breaking}}
	if ir, gaps, err = Build(spec, inv, b); err != nil || len(gaps) != 1 || len(ir.Model.Channels) != 0 {
		t.Fatalf("unchanged image: gaps %+v err %v", gaps, err)
	}
}

// RL-FR-15/RL-FR-09: a wire-breaking gRPC change leaves no plan that keeps old callers working;
// a compatible change does not constrain the plan.
func TestPlannerGRPCBreakingChange(t *testing.T) {
	p := planner(t)
	for _, tc := range []struct {
		sev  grpcwire.Severity
		want string
	}{{grpcwire.Breaking, "NO_MODEL_PLAN"}, {grpcwire.Compatible, "MODEL_CANDIDATES"}, {grpcwire.Lossy, "INCONCLUSIVE"}} {
		spec, inv, b := synthetic()
		inv.Usage = []inventory.VersionUsage{
			{Service: "api", Version: "old", Requires: []string{"col:t.old"}},
			{Service: "api", Version: "new", Requires: []string{"col:t.new"}},
		}
		inv.RPC = []inventory.RPCCompat{{Service: "api", OldContract: "g1", NewContract: "g2", Approved: true, Verdict: tc.sev,
			Findings: []grpcwire.Finding{{Rule: grpcwire.RuleFieldRenumbered, Severity: tc.sev, Subject: "shop.v1.Order.qty", Detail: "x"}}}}
		ir, _, err := Build(spec, inv, b)
		if err != nil {
			t.Fatal(err)
		}
		res, _, err := p.Plan(context.Background(), ir, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Verdict != tc.want {
			t.Fatalf("%s: verdict %s, want %s", tc.sev, res.Verdict, tc.want)
		}
	}
}
