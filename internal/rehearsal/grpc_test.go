package rehearsal

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-15: workload grpc actions get the old/new contracts the inventory compared.
func TestGRPCCallers(t *testing.T) {
	root := "../../examples/grpc-contracts/proto/v1"
	c, _, err := grpcwire.ParseProto(context.Background(), "", "shop/v1/orders.proto", func(p string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := &releases.Registry{Contracts: map[string]releases.Contract{"g1": {GRPC: c}, "g2": {GRPC: c}, "half": {}}}
	inv := &inventory.Inventory{RPC: []inventory.RPCCompat{
		{Service: "api", OldContract: "g1", NewContract: "g2"},
		{Service: "worker", OldContract: "g1", NewContract: "half"},
	}}
	get := grpcCallers(reg, inv)
	codec := get("api")
	if codec == nil {
		t.Fatal("api has old and new grpc contracts")
	}
	if _, err := codec.EncodeRequest("new", "shop.v1.Orders/GetOrder", map[string]any{"id": "x"}); err != nil {
		t.Fatal(err)
	}
	if get("worker") != nil || get("ghost") != nil || grpcCallers(nil, nil)("api") != nil {
		t.Fatal("services without both contracts must have no codec")
	}
}
