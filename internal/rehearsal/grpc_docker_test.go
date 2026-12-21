package rehearsal

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

func copyDirTo(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func replaceIn(t *testing.T, path, old, new string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("%s lacks %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

const ordersService = `  orders-grpc:
    image: rolloutlab-example/grpc-orders:%s
    deploy:
      replicas: 2
      update_config: {parallelism: 1, order: start-first}
    labels:
      rolloutlab.io/kind: http
      rolloutlab.io/protocol: grpc
      rolloutlab.io/port: "50051"
      rolloutlab.io/owner: team-orders
`

// grpcEnv is the warehouse project plus the example gRPC orders service (examples/grpc-contracts/app,
// built by just example-images) moving from v1 to newVersion (v2 or v2-compatible). The workload
// is replaced by one per-version gRPC actor; warehouse invariants are not evaluated here.
func grpcEnv(t *testing.T, newVersion string, actions []releases.WorkloadAction) *Env {
	t.Helper()
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket to run lab rehearsals")
	}
	rt, err := lab.NewDockerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	copyDirTo(t, "../../examples/warehouse", dir)
	copyDirTo(t, "../../examples/grpc-contracts", filepath.Join(dir, "grpc"))
	for _, f := range []string{"orders-grpc-v1.yaml", "orders-grpc-v2.yaml", "orders-grpc-v2-compatible.yaml"} {
		replaceIn(t, filepath.Join(dir, "grpc/contracts", f), "service: api", "service: orders-grpc")
	}
	for v, f := range map[string]string{"v1": "compose.v1.yaml", newVersion: "compose.v2.yaml"} {
		p := filepath.Join(dir, "deploy", f)
		b, _ := os.ReadFile(p)
		if err := os.WriteFile(p, append(b, []byte(strings.ReplaceAll(ordersService, "%s", v))...), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	replaceIn(t, filepath.Join(dir, "rolloutlab.yaml"), "contracts: [contracts/*.yaml]", "contracts: [contracts/*.yaml, grpc/contracts/*.yaml]")
	replaceIn(t, filepath.Join(dir, "rolloutlab.yaml"), "images:\n", "images:\n  - {ref: grpc-orders-v1, image: \"rolloutlab-example/grpc-orders:v1\"}\n  - {ref: grpc-orders-new, image: \"rolloutlab-example/grpc-orders:"+newVersion+"\"}\n")
	replaceIn(t, filepath.Join(dir, "release.yaml"), "services: [api]", "services: [api, orders-grpc]")
	replaceIn(t, filepath.Join(dir, "release.yaml"), "contracts: [orders-api-v1, orders-api-v2]", "contracts: [orders-api-v1, orders-api-v2, orders-grpc-v1, orders-grpc-"+newVersion+"]")
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	inv, err := inventory.Build(reg, spec, inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.RPC) != 1 || inv.RPC[0].Service != "orders-grpc" {
		t.Fatalf("grpc compatibility not computed: %+v", inv.RPC)
	}
	imgs := map[string]string{}
	for _, im := range reg.Project.Images {
		ii, err := rt.C.ImageInspect(context.Background(), im.Image)
		if err != nil {
			t.Skip("example image missing (just example-images): ", err)
		}
		imgs[im.Image] = ii.ID
	}
	env, _, _, err := NewEnv(EnvInput{Registry: reg, Spec: spec, Inventory: inv, Runtime: rt, Images: imgs, LeaseSeconds: 900})
	if err != nil {
		t.Fatal(err)
	}
	env.Workload.Actors = []releases.WorkloadActor{{ID: "grpc-client", Target: "orders-grpc", PerVersion: true, Actions: actions}}
	env.Workload.Schedule.PerStep, env.Workload.Schedule.MaxRPS, env.Workload.Schedule.MinActionsPerVersion = 12, 0, 12
	env.Workload.Faults = nil
	env.Invariants = nil
	return env
}

func grpcActions(withCancel bool) []releases.WorkloadAction {
	a := []releases.WorkloadAction{
		{ID: "create", Kind: "grpc", Weight: 2, RPC: "shop.v1.Orders/CreateOrder", Body: map[string]string{"sku": "$pick:sku-1|sku-2", "qty": "$int:1|9"},
			Ack: &releases.WorkloadAck{IDField: "id", Fields: []string{"qty"}}},
		{ID: "reject", Kind: "grpc", Weight: 1, RPC: "shop.v1.Orders/CreateOrder", Body: map[string]string{"sku": "sku-1", "qty": "0"}, IntentionalCodes: []int{3}},
		{ID: "get-old", Kind: "grpc", Weight: 2, RPC: "shop.v1.Orders/GetOrder", Body: map[string]string{"id": "$ledger.id"}, Compare: []string{"qty"}},
		{ID: "get-new", Kind: "grpc", Weight: 2, RPC: "shop.v1.Orders/GetOrder", Caller: "new", Body: map[string]string{"id": "$ledger.id"}, Compare: []string{"qty"}},
	}
	if withCancel {
		a = append(a, releases.WorkloadAction{ID: "cancel-new", Kind: "grpc", Weight: 1, RPC: "shop.v1.Orders/CancelOrder", Caller: "new", Body: map[string]string{"id": "$ledger.id"}})
	}
	return a
}

// classes counts outcome classes by action and served version.
func classes(outs []workload.Outcome) map[string]map[string]int {
	m := map[string]map[string]int{}
	for _, o := range outs {
		if o.Kind != "grpc" {
			continue
		}
		k := o.Action + "@" + o.Served
		if m[k] == nil {
			m[k] = map[string]int{}
		}
		m[k][o.Class]++
	}
	return m
}

// RL-FR-15, RL-FR-12, RL-T-14: unary gRPC calls of old and new callers against real old and new
// replicas in the lab (a mixed window, then a window with new replicas only). The breaking v2 renumbers Order.qty: an old caller reading from a new
// replica (and a new caller reading from an old one) sees a different value than it wrote, which
// the lab observes as read mismatches; CancelOrder of a new caller is UNIMPLEMENTED on old replicas.
// Replicas become ready only through grpc.health.v1.
func TestDockerGRPCBreakingChange(t *testing.T) {
	env := grpcEnv(t, "v2", grpcActions(true))
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	tr := env.Run(ctx, []string{"deploy:orders-grpc", "deploy:orders-grpc"}, RunOptions{LabID: labID("t-grpc-b-")})
	if tr.InfraError != "" {
		t.Fatalf("infra: %s", tr.InfraError)
	}
	c := classes(tr.Outcomes)
	t.Logf("outcomes: %v", c)
	for _, k := range []string{"get-old@old", "get-new@new", "cancel-new@new", "create@old", "create@new"} {
		if c[k][workload.OK] == 0 {
			t.Fatalf("%s: no OK outcome: %v", k, c)
		}
	}
	if c["reject@old"][workload.Intentional] == 0 || c["reject@new"][workload.Intentional] == 0 {
		t.Fatalf("INVALID_ARGUMENT must be an intentional rejection: %v", c)
	}
	if c["get-old@new"][workload.Mismatch] == 0 {
		t.Fatalf("old caller on a new replica must observe the renumbered qty: %v", c)
	}
	if c["cancel-new@old"][workload.Unexpected] == 0 {
		t.Fatalf("new caller's CancelOrder on an old replica must be UNIMPLEMENTED: %v", c)
	}
	for k, m := range c {
		if m[workload.ServerError] > 0 || m[workload.Transport] > 0 || m[workload.Unsupported] > 0 {
			t.Fatalf("%s: unexpected classes %v", k, m)
		}
	}
}

// RL-FR-15: the additive v2 keeps old and new callers working on every replica.
func TestDockerGRPCCompatibleChange(t *testing.T) {
	env := grpcEnv(t, "v2-compatible", grpcActions(false))
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	tr := env.Run(ctx, []string{"deploy:orders-grpc", "deploy:orders-grpc"}, RunOptions{LabID: labID("t-grpc-c-")})
	if tr.InfraError != "" {
		t.Fatalf("infra: %s", tr.InfraError)
	}
	c := classes(tr.Outcomes)
	t.Logf("outcomes: %v", c)
	for k, m := range c {
		for cls, n := range m {
			if n > 0 && cls != workload.OK && cls != workload.Intentional && cls != workload.Skipped {
				t.Fatalf("%s: %d %s outcomes: %v", k, n, cls, c)
			}
		}
	}
	for _, k := range []string{"get-old@new", "get-new@old", "create@new"} {
		if c[k][workload.OK] == 0 {
			t.Fatalf("%s: no OK outcome: %v", k, c)
		}
	}
}
