package inventory

import (
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

func buildExample(t *testing.T, dir string) *Inventory {
	t.Helper()
	reg, err := releases.LoadDir("../../examples/" + dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := reg.Releases["release.yaml"]
	approved := map[string]bool{}
	for _, id := range spec.Contracts {
		approved[id] = true
	}
	inv, err := Build(reg, spec, Options{ApprovedContracts: approved})
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func usageOf(inv *Inventory, svc, version string) VersionUsage {
	for _, u := range inv.Usage {
		if u.Service == svc && u.Version == version {
			return u
		}
	}
	return VersionUsage{}
}

func routeSet(u VersionUsage) []string {
	var out []string
	for _, r := range u.Routes {
		out = append(out, r.Framework+" "+r.Method+" "+NormalizeRoutePath(r.Path))
	}
	slices.Sort(out)
	return out
}

// checkWarehouseUsage asserts the warehouse scenario semantics for one reference app: the old
// version reads and writes orders.status, the new one only orders.shipping_status, and old inserts
// invalidate the backfill (RL-FR-04).
func checkWarehouseUsage(t *testing.T, u1, u2 VersionUsage) {
	t.Helper()
	if !slices.Contains(u1.Requires, "col:orders.status") || slices.Contains(u2.Requires, "col:orders.status") || !slices.Contains(u2.Requires, "col:orders.shipping_status") {
		t.Fatalf("usage old=%v new=%v", u1.Requires, u2.Requires)
	}
	if !slices.Contains(u1.Invalidates, "backfilled:orders.shipping_status") {
		t.Fatalf("old inserts without shipping_status must invalidate the backfill: %v", u1.Invalidates)
	}
	if len(u1.Dynamic) != 0 || len(u2.Dynamic) != 0 {
		t.Fatalf("reference SQL must be static: %v %v", u1.Dynamic, u2.Dynamic)
	}
}

func noSurfaceGaps(t *testing.T, inv *Inventory) {
	t.Helper()
	for _, p := range []string{"api:", "event:", "source:", "service:"} {
		if u := unknownsWith(inv, p); len(u) != 0 {
			t.Fatalf("%s unknowns: %+v", p, u)
		}
	}
}

// RL-FR-04, RL-FR-10: the Go net/http reference app and its RabbitMQ worker are inventoried like the
// FastAPI one: routes with provenance matching the API contracts, SQL usage per version, the queue
// consumer matching its event contract, and no unknowns about routes, channels or data usage.
func TestGoReferenceAppInventory(t *testing.T) {
	inv := buildExample(t, "warehouse-go")
	if len(inv.Services) != 2 {
		t.Fatalf("services: %+v", inv.Services)
	}
	noSurfaceGaps(t, inv)
	a1, a2 := usageOf(inv, "api", "old"), usageOf(inv, "api", "new")
	checkWarehouseUsage(t, a1, a2)
	want := []string{"go-net/http GET /healthz", "go-net/http GET /orders/{}", "go-net/http POST /orders"}
	for _, u := range []VersionUsage{a1, a2} {
		if got := routeSet(u); !slices.Equal(got, want) {
			t.Fatalf("%s routes %v", u.Version, got)
		}
	}
	if !strings.HasPrefix(a1.Routes[0].Ref, "app/v1/main.go@5d2e8f1a4c7b:") {
		t.Fatalf("route provenance: %+v", a1.Routes[0])
	}
	w1, w2 := usageOf(inv, "worker", "old"), usageOf(inv, "worker", "new")
	checkWarehouseUsage(t, w1, w2)
	for _, u := range []VersionUsage{w1, w2} {
		if len(u.Messaging) != 1 || u.Messaging[0].Channel != "orders.created" || u.Messaging[0].Direction != "consume" || u.Messaging[0].Broker != "rabbitmq" {
			t.Fatalf("%s messaging: %+v", u.Version, u.Messaging)
		}
		if len(u.Channels) != 1 || u.Channels[0].Channel != "orders.created" || !u.Channels[0].DuplicatesAllowed {
			t.Fatalf("%s contract channels: %+v", u.Version, u.Channels)
		}
	}
	classes := map[string]bool{}
	for _, c := range inv.Changes {
		classes[c.Class] = true
	}
	for _, c := range []string{"db", "api", "image", "worker"} {
		if !classes[c] {
			t.Fatalf("change class %s missing: %+v", c, inv.Changes)
		}
	}
}

// RL-FR-04, RL-FR-10: the NestJS reference app is inventoried like the FastAPI one: controller
// routes (prefix joined) matching the API contracts, SQL usage per version and no route unknowns.
func TestNestJSReferenceAppInventory(t *testing.T) {
	inv := buildExample(t, "warehouse-nestjs")
	noSurfaceGaps(t, inv)
	a1, a2 := usageOf(inv, "api", "old"), usageOf(inv, "api", "new")
	checkWarehouseUsage(t, a1, a2)
	want := []string{"nestjs GET /healthz", "nestjs GET /orders/{}", "nestjs POST /orders"}
	for _, u := range []VersionUsage{a1, a2} {
		if got := routeSet(u); !slices.Equal(got, want) {
			t.Fatalf("%s routes %v", u.Version, got)
		}
	}
	if !strings.Contains(a2.Routes[0].Ref, "@e8b1d4a7c0f3:") {
		t.Fatalf("route provenance: %+v", a2.Routes[0])
	}
}
