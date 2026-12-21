package releases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
)

// grpcProject copies the warehouse example with the gRPC contract example under grpc/ and lists
// the given grpc contracts in the release (RL-FR-15).
func grpcProject(t *testing.T, contracts ...string) string {
	t.Helper()
	dir := t.TempDir()
	copyTree(t, example, dir)
	copyTree(t, "../../examples/grpc-contracts", filepath.Join(dir, "grpc"))
	rewriteProject(t, dir, "contracts: [contracts/*.yaml]", "contracts: [contracts/*.yaml, grpc/contracts/*.yaml]")
	if len(contracts) > 0 {
		p := filepath.Join(dir, "release.yaml")
		b, _ := os.ReadFile(p)
		s := strings.Replace(string(b), "contracts: [orders-api-v1, orders-api-v2]", "contracts: [orders-api-v1, orders-api-v2, "+strings.Join(contracts, ", ")+"]", 1)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestGRPCContractImport(t *testing.T) {
	dir := grpcProject(t, "orders-grpc-v1", "orders-grpc-v2")
	reg, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := reg.Contracts["orders-grpc-v1"]
	if c.GRPC == nil || len(c.GRPC.Services) != 1 || c.GRPC.Services[0].Name != "shop.v1.Orders" {
		t.Fatalf("grpc model: %+v", c.GRPC)
	}
	im := reg.Imported["orders-grpc-v1"]
	if im.Plugin != grpcwire.ImporterID || im.SourceDigest == "" {
		t.Fatalf("import record: %+v", im)
	}
	spec := reg.Releases["release.yaml"]
	res, _, err := Resolve(spec, reg)
	if err != nil {
		t.Fatal(err)
	}
	d1 := res.Inputs.Contracts["orders-grpc-v1"]
	if d1 == "" {
		t.Fatalf("grpc contract digest missing: %+v", res.Inputs.Contracts)
	}
	// Approval binds imported files too: editing an imported file changes the contract digest (RL-FR-05).
	common := filepath.Join(dir, "grpc/proto/v1/shop/v1/common.proto")
	b, _ := os.ReadFile(common)
	if err := os.WriteFile(common, append(b, []byte("message Extra { string x = 1; }\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	reg2, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	res2, _, err := Resolve(reg2.Releases["release.yaml"], reg2)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Inputs.Contracts["orders-grpc-v1"] == d1 {
		t.Fatal("editing an imported proto file must change the contract digest")
	}
}

func TestGRPCContractDescriptorSet(t *testing.T) {
	dir := grpcProject(t)
	reg, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	set := reg.Contracts["orders-grpc-v1"].GRPC
	// A FileDescriptorSet source of the same contract imports the same model.
	data, err := set.DescriptorSet()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "grpc/orders-v1.protoset"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	writeContract(t, dir, "orders-grpc-v1", "source: {format: protoset, file: grpc/orders-v1.protoset}")
	reg2, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reg2.Contracts["orders-grpc-v1"].GRPC; got == nil || len(got.Messages) != len(set.Messages) || len(got.Services) != 1 {
		t.Fatalf("protoset model: %+v", got)
	}
}

// writeContract replaces the source line of a copied grpc contract.
func writeContract(t *testing.T, dir, id, source string) {
	t.Helper()
	p := filepath.Join(dir, "grpc/contracts", id+".yaml")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "source:") {
			l = source
		}
		out = append(out, l)
	}
	if err := os.WriteFile(p, []byte(strings.Join(out, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGRPCContractDenied(t *testing.T) {
	cases := map[string]struct {
		edit func(t *testing.T, dir string)
		want string
	}{
		"plugin format for grpc": {func(t *testing.T, dir string) {
			writeContract(t, dir, "orders-grpc-v1", "source: {format: openapi3, file: grpc/proto/v1/shop/v1/orders.proto}")
		}, "orders-grpc-v1"},
		"no source": {func(t *testing.T, dir string) { writeContract(t, dir, "orders-grpc-v1", "") }, "orders-grpc-v1"},
		"inline api": {func(t *testing.T, dir string) {
			writeContract(t, dir, "orders-grpc-v1", "source: {format: proto, root: grpc/proto/v1, file: grpc/proto/v1/shop/v1/orders.proto}\napi: {routes: []}")
		}, "orders-grpc-v1"},
		"syntax error": {func(t *testing.T, dir string) {
			_ = os.WriteFile(filepath.Join(dir, "grpc/proto/v1/shop/v1/orders.proto"), []byte("syntax = \"proto3\"; message {"), 0o644)
		}, "orders-grpc-v1"},
		"missing import": {func(t *testing.T, dir string) {
			_ = os.Remove(filepath.Join(dir, "grpc/proto/v1/shop/v1/common.proto"))
		}, "orders-grpc-v1"},
		"imports outside root": {func(t *testing.T, dir string) {
			writeContract(t, dir, "orders-grpc-v1", "source: {format: proto, root: grpc/proto/v1/shop, file: grpc/proto/v1/shop/v1/orders.proto}")
		}, "orders-grpc-v1"},
		"not a descriptor set": {func(t *testing.T, dir string) {
			writeContract(t, dir, "orders-grpc-v1", "source: {format: protoset, file: grpc/proto/v1/shop/v1/orders.proto}")
		}, "FileDescriptorSet"},
		"proto format for an api contract": {func(t *testing.T, dir string) {
			p := filepath.Join(dir, "grpc/contracts/orders-grpc-v1.yaml")
			b, _ := os.ReadFile(p)
			_ = os.WriteFile(p, []byte(strings.Replace(string(b), "contractKind: grpc", "contractKind: api", 1)), 0o644)
		}, "grpc contracts only"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := grpcProject(t)
			tc.edit(t, dir)
			_, err := LoadDir(dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if domain.CodeOf(err) != domain.CodeInvalidInput {
				t.Fatalf("err = %v, want INVALID_INPUT", err)
			}
		})
	}
}
