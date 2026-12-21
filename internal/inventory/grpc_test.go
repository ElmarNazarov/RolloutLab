package inventory

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// grpcRegistry loads the warehouse example with the gRPC contract example under grpc/ and the given
// grpc contracts in the release (RL-FR-15).
func grpcRegistry(t *testing.T, contracts ...string) (*releases.Registry, releases.ReleaseSpec) {
	t.Helper()
	dir := copyWarehouse(t)
	src := "../../examples/grpc-contracts"
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		dst := filepath.Join(dir, "grpc", rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	for f, pair := range map[string][2]string{
		"rolloutlab.yaml": {"contracts: [contracts/*.yaml]", "contracts: [contracts/*.yaml, grpc/contracts/*.yaml]"},
		"release.yaml":    {"contracts: [orders-api-v1, orders-api-v2]", "contracts: [orders-api-v1, orders-api-v2, " + strings.Join(contracts, ", ") + "]"},
	} {
		p := filepath.Join(dir, f)
		b, _ := os.ReadFile(p)
		if !strings.Contains(string(b), pair[0]) {
			t.Fatalf("%s lacks %q", f, pair[0])
		}
		_ = os.WriteFile(p, []byte(strings.Replace(string(b), pair[0], pair[1], 1)), 0o644)
	}
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return reg, reg.Releases["release.yaml"]
}

// RL-FR-04/RL-FR-15: gRPC wire differences are classified api changes with the contract as source.
func TestGRPCWireChangesClassified(t *testing.T) {
	reg, spec := grpcRegistry(t, "orders-grpc-v1", "orders-grpc-v2")
	inv, err := Build(reg, spec, Options{ApprovedContracts: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.RPC) != 1 || inv.RPC[0].Verdict != grpcwire.Breaking || inv.RPC[0].Approved || inv.RPC[0].OldContract != "orders-grpc-v1" {
		t.Fatalf("rpc compat: %+v", inv.RPC)
	}
	want := []string{
		"grpc breaking FIELD_RENUMBERED shop.v1.Order.qty",
		"grpc breaking ENUM_VALUE_REMOVED shop.v1.State.SHIPPED",
		"grpc mixed-window RPC_ADDED shop.v1.Orders/CancelOrder",
		"grpc mixed-window ENUM_VALUE_ADDED shop.v1.State.DISPATCHED",
		"grpc compatible FIELD_ADDED shop.v1.Order.shipping_status",
	}
	for _, w := range want {
		found := false
		for _, c := range inv.Changes {
			found = found || (c.Class == "api" && c.Subject == "api" && c.Source == "contract:orders-grpc-v2" && strings.HasPrefix(c.Detail, w))
		}
		if !found {
			t.Fatalf("change %q missing: %+v", w, inv.Changes)
		}
	}
	inv, err = Build(reg, spec, Options{ApprovedContracts: map[string]bool{"orders-grpc-v1": true, "orders-grpc-v2": true}})
	if err != nil {
		t.Fatal(err)
	}
	if !inv.RPC[0].Approved {
		t.Fatal("approved contracts must be marked approved")
	}
}

func TestGRPCCompatibleChangeAndMissingSide(t *testing.T) {
	reg, spec := grpcRegistry(t, "orders-grpc-v1", "orders-grpc-v2-compatible")
	inv, err := Build(reg, spec, Options{ApprovedContracts: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.RPC) != 1 || inv.RPC[0].Verdict != grpcwire.Compatible || len(inv.RPC[0].Findings) != 1 {
		t.Fatalf("rpc compat: %+v", inv.RPC)
	}
	reg, spec = grpcRegistry(t, "orders-grpc-v2")
	inv, err = Build(reg, spec, Options{ApprovedContracts: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range inv.Unknowns {
		found = found || u.Subject == "grpc:api"
	}
	if !found || len(inv.RPC) != 0 {
		t.Fatalf("one-sided grpc contract must be UNKNOWN: %+v %+v", inv.Unknowns, inv.RPC)
	}
}
